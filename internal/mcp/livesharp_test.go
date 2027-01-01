// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

// sharpBrowser is a real headless Chromium at 800x600 for the live view.
// Without one the test skips on a developer machine and fails on CI.
func sharpBrowser(t *testing.T) *browser.Browser {
	t.Helper()
	bin := os.Getenv("OPENBASE_TEST_CHROME")
	if bin == "" {
		if home, err := os.UserHomeDir(); err == nil {
			if m, _ := filepath.Glob(filepath.Join(home, ".cache", "ms-playwright", "chromium-*", "chrome-linux*", "chrome")); len(m) > 0 {
				bin = m[len(m)-1]
			}
		}
	}
	if bin == "" {
		if os.Getenv("CI") == "true" {
			t.Fatal("no Chromium on CI: set OPENBASE_TEST_CHROME")
		}
		t.Skip("no Chromium: set OPENBASE_TEST_CHROME to run the real-browser tests")
	}
	dir, err := os.MkdirTemp("", "openbase-chrome-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	cmd := exec.Command(bin, "--headless=new", "--no-sandbox", "--disable-gpu", "--window-size=800,600", "--remote-debugging-port=0", "--user-data-dir="+dir, "about:blank") // #nosec G204 -- the test's own Chromium
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	ws := ""
	for deadline := time.Now().Add(30 * time.Second); ws == "" && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		b, _ := os.ReadFile(filepath.Join(dir, "DevToolsActivePort")) // #nosec G304 -- the test's own profile
		if l := strings.Split(strings.TrimSpace(string(b)), "\n"); len(l) == 2 {
			ws = "ws://127.0.0.1:" + l[0] + l[1]
		}
	}
	if ws == "" {
		t.Fatal("Chromium did not start")
	}
	d := browser.NewDriver(func(context.Context, string) (string, string, error) { return ws, "", nil }, slog.New(slog.DiscardHandler))
	t.Cleanup(d.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for {
		b, err := d.Get(ctx, "s1")
		if err == nil {
			return b
		}
		if ctx.Err() != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// watchFor polls the view for d and returns each frame's width.
func watchFor(t *testing.T, v *localLive, d time.Duration, width int) (widths []int) {
	t.Helper()
	after := int64(0)
	for end := time.Now().Add(d); time.Now().Before(end); {
		f, _ := v.poll(t.Context(), "", after, 200*time.Millisecond, width)
		if f == nil {
			continue
		}
		after = f.Seq
		c, err := jpeg.DecodeConfig(bytes.NewReader(f.JPEG))
		if err != nil {
			t.Fatal(err)
		}
		widths = append(widths, c.Width)
	}
	return widths
}

// On a high-density screen the live view shows a still page at twice its
// scale, without ever going back to the screencast's blurred copy, and the
// screencast itself while the page moves. Neither the page nor the agent's
// own screenshots notice.
func TestLocalLiveViewIsSharp(t *testing.T) {
	b := sharpBrowser(t)
	l := &localSide{b: b}
	v := l.liveHub()
	t.Cleanup(v.close)
	open := func(body string) {
		t.Helper()
		if _, err := b.Navigate(t.Context(), "", "data:text/html,"+url.PathEscape("<body>"+body+"<script>seen=[];addEventListener('resize',()=>seen.push('resize'));matchMedia('(min-resolution: 1.5dppx)').addEventListener('change',()=>seen.push('dpr'))</script>"), 10*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	page := func() int {
		t.Helper()
		_, info, err := b.Still(t.Context(), "", liveMaxWidth)
		if err != nil {
			t.Fatal(err)
		}
		return int(info.DeviceWidth)
	}

	open("<h1>Still</h1>")
	w := page()
	// The same page on an ordinary screen: no more than it has.
	for _, got := range watchFor(t, v, 700*time.Millisecond, liveMaxWidth) {
		if got != w {
			t.Fatalf("an ordinary screen got a %d wide frame of a %d wide page", got, w)
		}
	}
	frames := watchFor(t, v, 1500*time.Millisecond, liveSharpWidth)
	if len(frames) == 0 || len(frames) > 3 || frames[len(frames)-1] != 2*w {
		t.Fatalf("a still page's frames are %v wide, want to end at %d and then none", frames, 2*w)
	}

	// A change now and then (a blinking caret) stays sharp: no flicker.
	open("<input autofocus><p id=n>0</p><script>setInterval(()=>n.textContent++,400)</script>")
	_ = watchFor(t, v, time.Second, liveSharpWidth)
	shots := make(chan string, 1)
	go func() {
		for range 15 { // the agent's screenshots meanwhile
			img, err := b.Screenshot(t.Context(), "", browser.ScreenshotOptions{})
			if err != nil {
				shots <- err.Error()
				return
			}
			c, err := png.DecodeConfig(bytes.NewReader(img))
			if err != nil || c.Width != w {
				shots <- fmt.Sprintf("the agent's screenshot is %d wide, want %d (%v)", c.Width, w, err)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		shots <- ""
	}()
	frames = watchFor(t, v, 2*time.Second, liveSharpWidth)
	if msg := <-shots; msg != "" {
		t.Error(msg)
	}
	if len(frames) < 3 {
		t.Errorf("only %d frames of a page that changes every 400 ms", len(frames))
	}
	for _, got := range frames {
		if got != 2*w {
			t.Errorf("a slowly changing page's frames are %v wide, want %d throughout", frames, 2*w)
			break
		}
	}

	// A moving page is smooth, and sharp again once it stops.
	open("<div id=m style='width:99px;height:99px;background:red'></div><script>const t0=performance.now();(function f(){const t=performance.now()-t0;m.style.transform='translate('+t/10+'px,'+t%200+'px)';if(t<2000)requestAnimationFrame(f)})()</script>")
	frames = watchFor(t, v, 3500*time.Millisecond, liveSharpWidth)
	if len(frames) < 30 {
		t.Errorf("only %d frames of two seconds of movement", len(frames))
	}
	if len(frames) == 0 || frames[len(frames)-1] != 2*w {
		t.Errorf("the page stopped and its last frame is not sharp: %v", frames)
	}
	if seen, err := b.Evaluate(t.Context(), "", "seen.length"); err != nil || string(seen) != "0" {
		t.Errorf("the page saw %s resizes or scale changes (%v)", seen, err)
	}
}

// Chromium shows a frame of the stream only when the next one arrives, so
// the last frame before the page goes still is sent twice; without that the
// view of a still page is black.
func TestLocalLiveViewRepeatsTheLastFrame(t *testing.T) {
	l, addr, token := startLive(t)
	parts := make(chan string, 20)
	l.live.put("t1", []byte("one"), browser.FrameInfo{})
	res, err := http.Get("http://" + addr + "/" + token + "/stream") // #nosec G107 -- the test's own loopback view
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	go func() {
		defer close(parts)
		_, params, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
		for r := multipart.NewReader(res.Body, params["boundary"]); ; {
			p, err := r.NextPart()
			if err != nil {
				return
			}
			b, _ := io.ReadAll(p)
			parts <- string(b)
		}
	}()
	for _, f := range []string{"one", "two"} {
		l.live.put("t1", []byte(f), browser.FrameInfo{}) // putting the same frame again is no new frame
		for n := range 2 {
			select {
			case got := <-parts:
				if got != f {
					t.Fatalf("part %d of frame %s is %q", n+1, f, got)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("frame %s was sent %d times, want 2", f, n)
			}
		}
	}
	select {
	case got := <-parts:
		t.Fatalf("a still page goes on sending %q", got)
	case <-time.After(5 * liveRepeat):
	}
}
