// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration && linux

package main

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/afterfault/openbase/internal/term"
)

// termPage is red until it is clicked, then blue; its title records input.
const termPage = `<title>ready</title><body style="margin:0;height:100vh;background:rgb(200,30,30)"><script>
addEventListener("mousedown",()=>{document.body.style.background="rgb(30,90,200)";document.title="clicked"});
addEventListener("keydown",e=>{document.title="key:"+e.key});
</script>`

// pty is a pseudo-terminal whose output the test reads and answers like a terminal would.
type pty struct {
	master, slave *os.File
	mu            sync.Mutex
	out           []byte
	done          chan struct{}
}

func ioctl(fd uintptr, req uint, arg unsafe.Pointer) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(req), uintptr(arg)); e != 0 {
		return e
	}
	return nil
}

func openPTY(t *testing.T, cols, rows, w, h uint16) *pty {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	var unlock int32
	var n uint32
	if err = ioctl(m.Fd(), syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err != nil { //nolint:gosec // ioctl needs the pointer
		t.Fatal(err)
	}
	if err = ioctl(m.Fd(), syscall.TIOCGPTN, unsafe.Pointer(&n)); err != nil { //nolint:gosec // ioctl needs the pointer
		t.Fatal(err)
	}
	s, err := os.OpenFile("/dev/pts/"+strconv.Itoa(int(n)), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	ws := [4]uint16{rows, cols, w, h}
	if err = ioctl(s.Fd(), syscall.TIOCSWINSZ, unsafe.Pointer(&ws)); err != nil { //nolint:gosec // ioctl needs the pointer
		t.Fatal(err)
	}
	p := &pty{master: m, slave: s, done: make(chan struct{})}
	t.Cleanup(func() { _ = m.Close() })
	return p
}

// read collects output until the last slave descriptor closes, answering
// device attributes so the probe ends the way it does in a real terminal.
func (p *pty) read() {
	defer close(p.done)
	buf := make([]byte, 1<<16)
	answered := false
	for {
		n, err := p.master.Read(buf)
		p.mu.Lock()
		p.out = append(p.out, buf[:n]...)
		ask := !answered && bytes.Contains(p.out, []byte("\x1b[c"))
		p.mu.Unlock()
		if ask {
			answered = true
			_, _ = p.master.WriteString("\x1b[?62;22c")
		}
		if err != nil {
			return
		}
	}
}

func (p *pty) since(off int) []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]byte(nil), p.out[min(off, len(p.out)):]...)
}

func (p *pty) size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.out)
}

func eventually(t *testing.T, what string, wait time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// blockToken is a truecolor SGR, any other escape, a half block or a space.
var blockToken = regexp.MustCompile("\x1b\\[(38|48);2;(\\d+);(\\d+);(\\d+)m|\x1b\\[[0-9;?]*[A-Za-z]|\u2580| ")

// colors counts reddish and bluish pixels (or half cells) in terminal output.
func colors(renderer string, out []byte) (red, blue int, err error) {
	classify := func(r, g, b int) {
		switch {
		case r > 150 && g < 90 && b < 90:
			red++
		case b > 150 && r < 90 && g < 150:
			blue++
		}
	}
	if renderer == term.RendererBlocks {
		// Colors are sent only when they change, so replay the stream and
		// count the cells drawn in each color.
		var fg, bg [3]int
		for _, m := range blockToken.FindAllSubmatch(out, -1) {
			switch {
			case len(m[1]) > 0:
				var c [3]int
				for i := range c {
					c[i], _ = strconv.Atoi(string(m[i+2]))
				}
				if string(m[1]) == "38" {
					fg = c
				} else {
					bg = c
				}
			case string(m[0]) == "\x1b[0m":
				fg, bg = [3]int{}, [3]int{}
			case string(m[0]) == " ":
				classify(bg[0], bg[1], bg[2])
			case string(m[0]) == "\u2580":
				classify(fg[0], fg[1], fg[2])
				classify(bg[0], bg[1], bg[2])
			}
		}
		return red, blue, nil
	}
	var payload strings.Builder
	for {
		start := bytes.Index(out, []byte("\x1b_G"))
		if start < 0 {
			return red, blue, nil
		}
		end := bytes.Index(out[start:], []byte("\x1b\\"))
		if end < 0 {
			return red, blue, nil
		}
		body := string(out[start+3 : start+end])
		out = out[start+end+2:]
		keys, data, _ := strings.Cut(body, ";")
		if strings.Contains(keys, "a=d") || strings.Contains(keys, "a=q") {
			continue
		}
		payload.WriteString(data)
		if strings.Contains(keys, "m=1") {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(payload.String())
		payload.Reset()
		if err != nil {
			return 0, 0, err
		}
		zr, err := zlib.NewReader(bytes.NewReader(raw))
		if err != nil {
			return 0, 0, err
		}
		pix, err := io.ReadAll(zr)
		if err != nil {
			return 0, 0, err
		}
		for i := 0; i+2 < len(pix); i += 3 {
			classify(int(pix[i]), int(pix[i+1]), int(pix[i+2]))
		}
	}
}

func TestTerminalClient(t *testing.T) {
	f := newStack(t)
	bin := filepath.Join(t.TempDir(), "openbase")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "./cmd/openbase")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	page := "data:text/html," + url.PathEscape(termPage)
	api := &term.API{Base: f.base, Key: f.key}

	start := func(t *testing.T, args ...string) (*pty, *exec.Cmd) {
		t.Helper()
		p := openPTY(t, 100, 40, 1000, 800)
		cmd := exec.CommandContext(t.Context(), bin, append([]string{"term", "--cell-size", "10x20"}, args...)...)
		cmd.Env = append(os.Environ(), "OPENBASE_API_KEY="+f.key, "OPENBASE_BASE_URL="+f.base, "TERM=xterm-256color", "COLORTERM=truecolor")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = p.slave, p.slave, p.slave
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_ = p.slave.Close()
		go p.read()
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		return p, cmd
	}
	title := func(t *testing.T, s term.Session) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		pages, err := api.Pages(ctx, s)
		if err != nil || len(pages) == 0 {
			return ""
		}
		return pages[0].Title
	}
	rendered := func(t *testing.T, p *pty, renderer string, off int, wantBlue bool) {
		t.Helper()
		eventually(t, "the page in the terminal", 45*time.Second, func() bool {
			red, blue, err := colors(renderer, p.since(off))
			if err != nil {
				t.Fatal(err)
			}
			if wantBlue {
				return blue > 200
			}
			return red > 200
		})
	}
	click := func(p *pty) {
		_, _ = p.master.WriteString("\x1b[<0;50;20M\x1b[<0;50;20m")
	}
	quit := func(t *testing.T, p *pty, cmd *exec.Cmd) string {
		t.Helper()
		_, _ = p.master.WriteString("\x1d")
		time.Sleep(100 * time.Millisecond)
		_, _ = p.master.WriteString("q")
		if err := cmd.Wait(); err != nil {
			t.Fatalf("exit: %v\n%q", err, tail(p.since(0)))
		}
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
			t.Fatal("terminal output did not end")
		}
		out := string(p.since(0))
		restore := strings.LastIndex(out, "\x1b[?1049l")
		if restore < 0 || !strings.Contains(out[strings.LastIndex(out, "\x1b[?1000l"):], "\x1b[?25h") {
			t.Fatalf("terminal not restored: %q", tail([]byte(out)))
		}
		return out[restore:]
	}

	t.Run("attach, render, click and type", func(t *testing.T) {
		b := f.create(t, f.key, `{"browserSettings":{"viewport":{"width":1000,"height":760}}}`)
		s := term.Session{ID: b.ID, Status: b.Status, SigningKey: b.SigningKey}
		p, cmd := start(t, "--session", b.ID, "--renderer", "blocks", page)
		rendered(t, p, term.RendererBlocks, 0, false)
		eventually(t, "the title", 10*time.Second, func() bool { return title(t, s) == "ready" })
		off := p.size()
		click(p)
		eventually(t, "the click to reach the page", 15*time.Second, func() bool { return title(t, s) == "clicked" })
		rendered(t, p, term.RendererBlocks, off, true)
		_, _ = p.master.WriteString("x")
		eventually(t, "the key to reach the page", 15*time.Second, func() bool { return title(t, s) == "key:x" })
		after := quit(t, p, cmd)
		if !strings.Contains(after, "still running") {
			t.Fatalf("attach should leave the session running: %q", after)
		}
		var got browser
		f.json(t.Context(), "GET", "/v1/sessions/"+b.ID, f.key, "").expect(t, 200, &got)
		if got.Status != "RUNNING" {
			t.Fatalf("attached session is %s after quit", got.Status)
		}
		f.release(t, f.key, b.ID)
	})

	t.Run("create, watch, take over and release", func(t *testing.T) {
		p, cmd := start(t, "--renderer", "kitty", "--readonly", page)
		rendered(t, p, term.RendererKitty, 0, false)
		var list []browser
		eventually(t, "the created session", 20*time.Second, func() bool {
			f.json(t.Context(), "GET", "/v1/sessions?status=RUNNING", f.key, "").expect(t, 200, &list)
			return len(list) == 1
		})
		s := term.Session{ID: list[0].ID, Status: list[0].Status, SigningKey: list[0].SigningKey}
		if s.SigningKey == "" {
			var full browser
			f.json(t.Context(), "GET", "/v1/sessions/"+s.ID, f.key, "").expect(t, 200, &full)
			s.SigningKey = full.SigningKey
		}
		eventually(t, "the title", 10*time.Second, func() bool { return title(t, s) == "ready" })
		click(p)
		time.Sleep(2 * time.Second)
		if got := title(t, s); got != "ready" {
			t.Fatalf("watch mode sent input to the page: title %q", got)
		}
		_, _ = p.master.WriteString("\x1d")
		time.Sleep(100 * time.Millisecond)
		_, _ = p.master.WriteString("c")
		time.Sleep(300 * time.Millisecond)
		off := p.size()
		click(p)
		eventually(t, "the click after taking over", 15*time.Second, func() bool { return title(t, s) == "clicked" })
		rendered(t, p, term.RendererKitty, off, true)
		after := quit(t, p, cmd)
		if !strings.Contains(after, "released session "+s.ID) {
			t.Fatalf("created session not released: %q", after)
		}
		var got browser
		f.json(t.Context(), "GET", "/v1/sessions/"+s.ID, f.key, "").expect(t, 200, &got)
		if got.Status == "RUNNING" {
			t.Fatal("created session still running after quit")
		}
	})

	t.Run("hangup releases a created session", func(t *testing.T) {
		p, cmd := start(t, "--renderer", "blocks", page)
		rendered(t, p, term.RendererBlocks, 0, false)
		var list []browser
		eventually(t, "the created session", 20*time.Second, func() bool {
			f.json(t.Context(), "GET", "/v1/sessions?status=RUNNING", f.key, "").expect(t, 200, &list)
			return len(list) == 1
		})
		id := list[0].ID
		if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		select {
		case err := <-exited:
			if err != nil {
				t.Fatalf("exit after SIGHUP: %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the client did not exit on SIGHUP")
		}
		var got browser
		f.json(t.Context(), "GET", "/v1/sessions/"+id, f.key, "").expect(t, 200, &got)
		if got.Status == "RUNNING" {
			t.Fatalf("session still running after SIGHUP: %q", tail(p.since(0)))
		}
		if !strings.Contains(string(p.since(0)), "released session "+id) {
			t.Fatalf("no release message: %q", tail(p.since(0)))
		}
	})

	t.Run("Ctrl+C stops a slow start", func(t *testing.T) {
		// A server that accepts connections and never answers.
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close() //nolint:errcheck // test listener
		var conns []net.Conn
		var mu sync.Mutex
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				mu.Lock()
				conns = append(conns, c)
				mu.Unlock()
			}
		}()
		defer func() {
			mu.Lock()
			for _, c := range conns {
				_ = c.Close()
			}
			mu.Unlock()
		}()
		p := openPTY(t, 100, 40, 1000, 800)
		cmd := exec.CommandContext(t.Context(), bin, "term", "--cell-size", "10x20", page)
		cmd.Env = append(os.Environ(), "OPENBASE_API_KEY="+f.key, "OPENBASE_BASE_URL=http://"+l.Addr().String(), "TERM=xterm-256color")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = p.slave, p.slave, p.slave
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_ = p.slave.Close()
		go p.read()
		eventually(t, "the start message", 10*time.Second, func() bool { return bytes.Contains(p.since(0), []byte("Starting a")) })
		_, _ = p.master.WriteString("\x03")
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		select {
		case err := <-exited:
			if err != nil {
				t.Fatalf("exit: %v %q", err, tail(p.since(0)))
			}
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatal("Ctrl+C did not stop the start")
		}
		if out := string(p.since(0)); !strings.Contains(out, "\x1b[?1049l") {
			t.Fatalf("terminal not restored: %q", tail(p.since(0)))
		}
	})

	t.Run("not a terminal", func(t *testing.T) {
		cmd := exec.CommandContext(t.Context(), bin, "term")
		cmd.Env = append(os.Environ(), "OPENBASE_API_KEY="+f.key, "OPENBASE_BASE_URL="+f.base)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || !strings.Contains(string(out), "terminal") {
			t.Fatalf("got %v: %s", err, out)
		}
	})
}

func tail(b []byte) string {
	if len(b) > 600 {
		b = b[len(b)-600:]
	}
	return fmt.Sprintf("%q", b)
}
