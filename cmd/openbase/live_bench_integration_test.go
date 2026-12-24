// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/store"
)

// benchLivePage has a colour block a key changes, an animated box and a page of
// text, so frames are the size of a real page's.
const benchLivePage = `<!doctype html><html><body style="margin:0;font:15px/1.5 serif">
<div id="b" style="height:240px;background:#000"></div>
<div id="m" style="position:absolute;top:250px;left:0;width:60px;height:60px;background:#36c"></div>
<div style="padding:80px 24px 0">TEXT</div>
<script>
addEventListener("keydown", (e) => {
  if (e.key === "a") { document.body.dataset.anim = document.body.dataset.anim ? "" : "1"; return; }
  document.getElementById("b").style.background = e.key === "r" ? "#f00" : e.key === "g" ? "#0f0" : "#00f";
});
let x = 0;
(function tick() { if (document.body.dataset.anim) { x = (x + 7) % (innerWidth - 60); document.getElementById("m").style.left = x + "px"; } requestAnimationFrame(tick); })();
</script></body></html>`

// delayProxy forwards TCP to target with a one-way delay each way and an
// optional rate cap, like a viewer on another network.
func delayProxy(t *testing.T, target string, oneWay time.Duration, bitsPerSecond float64) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	pipe := func(dst, src net.Conn) {
		type chunk struct {
			at   time.Time
			data []byte
		}
		ch := make(chan chunk, 4096)
		go func() {
			defer close(ch)
			buf := make([]byte, 32<<10)
			for {
				n, err := src.Read(buf)
				if n > 0 {
					ch <- chunk{time.Now().Add(oneWay), slices.Clone(buf[:n])}
				}
				if err != nil {
					return
				}
			}
		}()
		for c := range ch {
			time.Sleep(time.Until(c.at))
			if _, err := dst.Write(c.data); err != nil {
				break
			}
			if bitsPerSecond > 0 {
				time.Sleep(time.Duration(float64(len(c.data)*8) / bitsPerSecond * float64(time.Second)))
			}
		}
		_ = dst.Close()
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				u, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", target)
				if err != nil {
					_ = c.Close()
					return
				}
				go pipe(u, c)
				pipe(c, u)
			}()
		}
	}()
	return ln.Addr().String()
}

type liveFrame struct {
	at   time.Time
	size int
	red  uint32
	grn  uint32
}

// TestLiveViewBench compares the viewer's old protocol (JSON frames the
// viewer acknowledges, quality 70) with binary frames the server
// acknowledges (quality 82) through a delayed link. Run it with
// OPENBASE_LIVE_BENCH=1; OPENBASE_LIVE_BENCH_RTT (default 60ms) and
// OPENBASE_LIVE_BENCH_MBPS (default 40, 0 for no cap) shape the link.
func TestLiveViewBench(t *testing.T) {
	if os.Getenv("OPENBASE_LIVE_BENCH") == "" {
		t.Skip("set OPENBASE_LIVE_BENCH=1")
	}
	rtt, mbps := 60*time.Millisecond, 40.0
	if v := os.Getenv("OPENBASE_LIVE_BENCH_RTT"); v != "" {
		rtt, _ = time.ParseDuration(v)
	}
	if v := os.Getenv("OPENBASE_LIVE_BENCH_MBPS"); v != "" {
		_, _ = fmt.Sscan(v, &mbps)
	}
	f := newStack(t)
	a := connectHTTP(t, f, f.key)
	created, _ := a.call("session_create", map[string]any{"viewport": "1280x800"})
	m := regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`).FindString(created)
	if m == "" {
		t.Fatalf("session_create: %s", created)
	}
	text := strings.Repeat("<p>The quick brown fox jumps over the lazy dog. Pack my box with five dozen liquor jugs. 0123456789 &mdash; How vexingly quick daft zebras jump!</p>", 40)
	a.call("navigate", map[string]any{"url": "data:text/html," + url.PathEscape(strings.Replace(benchLivePage, "TEXT", text, 1))})
	snap, _ := a.call("snapshot", map[string]any{"compact": true})
	t.Logf("page: %.300s", snap)
	token := "bench-" + uuid.NewString()
	h, err := f.db.CreateHandoff(t.Context(), store.Handoff{ProjectID: f.project, SessionID: m, Message: "bench", AllowInput: true, ExpiresAt: time.Now().Add(10 * time.Minute)}, auth.Digest(token))
	if err != nil {
		t.Fatal(err)
	}
	live := "/live/" + m + "?handoff=" + h.ID + "&token=" + token
	var pages []struct{ ID string }
	f.json(t.Context(), "GET", strings.Replace(live, "?", "/pages?", 1), "", "").expect(t, 200, &pages)
	proxy := delayProxy(t, strings.TrimPrefix(f.base, "http://"), rtt/2, mbps*1e6)

	run := func(bin bool) (lat []time.Duration, fps, kbps float64, avgKB float64) {
		q := live
		if bin {
			q += "&frames=bin"
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		c, _, err := websocket.Dial(ctx, "ws://"+proxy+strings.Replace(q, "?", "/ws?", 1)+"&pageId="+pages[0].ID, &websocket.DialOptions{HTTPHeader: map[string][]string{"Origin": {f.base}}}) //nolint:bodyclose // Dial owns it
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseNow() //nolint:errcheck // teardown
		c.SetReadLimit(64 << 20)
		var seq atomic.Int64
		send := func(method string, params any) {
			b, _ := json.Marshal(map[string]any{"id": seq.Add(1), "method": method, "params": params})
			_ = c.Write(ctx, websocket.MessageText, b)
		}
		frames := make(chan liveFrame, 1024)
		go func() {
			defer close(frames)
			for {
				typ, data, err := c.Read(ctx)
				if err != nil {
					return
				}
				var img []byte
				switch {
				case typ == websocket.MessageBinary:
					n := binary.BigEndian.Uint32(data)
					img = data[4+n:]
				case typ == websocket.MessageText && bytes.Contains(data, []byte(`"error"`)):
					t.Logf("reply: %.300s", data)
					continue
				case bytes.Contains(data, []byte("Page.screencastFrame")):
					var fr struct {
						Params struct {
							Data      string
							SessionID int64
						}
					}
					_ = json.Unmarshal(data, &fr)
					// The old viewer acknowledged as it set the image.
					send("Page.screencastFrameAck", map[string]any{"sessionId": fr.Params.SessionID})
					img, _ = base64.StdEncoding.DecodeString(fr.Params.Data)
				default:
					continue
				}
				at := time.Now()
				dec, err := jpeg.Decode(bytes.NewReader(img))
				if err != nil {
					continue
				}
				r, g, _, _ := dec.At(dec.Bounds().Dx()/2, 100*dec.Bounds().Dy()/800).RGBA()
				frames <- liveFrame{at: at, size: len(img), red: r >> 8, grn: g >> 8}
			}
		}()
		quality := 70
		if bin {
			quality = 82
		}
		send("Page.startScreencast", map[string]any{"format": "jpeg", "quality": quality, "everyNthFrame": 1})
		drain := func(d time.Duration) (n, bytes int) {
			end := time.After(d)
			for {
				select {
				case fr, ok := <-frames:
					if !ok {
						return
					}
					n++
					bytes += fr.size
				case <-end:
					return
				}
			}
		}
		first := <-frames
		t.Logf("first frame: %d bytes, sampled red %d green %d", first.size, first.red, first.grn)
		drain(2 * time.Second)
		// Latency: a key turns the block red or green; the time until a
		// frame shows it.
		for i := range 20 {
			key, red := "g", false
			if i%2 == 0 {
				key, red = "r", true
			}
			start := time.Now()
			send("Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": key, "text": key})
			send("Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": key})
			deadline := time.After(10 * time.Second)
		wait:
			for {
				select {
				case fr := <-frames:
					if (red && fr.red > 200 && fr.grn < 60) || (!red && fr.grn > 200 && fr.red < 60) {
						lat = append(lat, fr.at.Sub(start))
						break wait
					}
				case <-deadline:
					t.Fatalf("no frame showed key %q", key)
				}
			}
			drain(150 * time.Millisecond)
		}
		send("Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": "a", "text": "a"})
		drain(time.Second)
		n, b := drain(8 * time.Second)
		send("Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": "a", "text": "a"})
		slices.Sort(lat)
		return lat, float64(n) / 8, float64(b) * 8 / 8 / 1000, float64(b) / float64(max(n, 1)) / 1000
	}
	pct := func(l []time.Duration, p float64) time.Duration { return l[int(p*float64(len(l)-1))] }
	var out strings.Builder
	fmt.Fprintf(&out, "link: RTT %s, %.0f Mbit/s\n| protocol | key-to-frame p50 | p95 | fps (animating) | kbit/s | KB/frame |\n|---|---|---|---|---|---|\n", rtt, mbps)
	for _, bin := range []bool{false, true} {
		name := "JSON, viewer acks, q70 (before)"
		if bin {
			name = "binary, server acks, q82 (after)"
		}
		lat, fps, kbps, kb := run(bin)
		fmt.Fprintf(&out, "| %s | %d ms | %d ms | %.1f | %.0f | %.0f |\n", name, pct(lat, .5).Milliseconds(), pct(lat, .95).Milliseconds(), fps, kbps, kb)
	}
	t.Log("\n" + out.String())
	if p := os.Getenv("OPENBASE_LIVE_BENCH_OUT"); p != "" {
		_ = os.WriteFile(p, []byte(out.String()), 0o600) //nolint:forbidigo // a bench report in a path the runner chose
	}
}
