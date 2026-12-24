// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package localcli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/local"
)

// testChrome is the browser for real-browser tests: OPENBASE_TEST_CHROME,
// else what Find finds. Without one they skip, except on CI.
func testChrome(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("OPENBASE_TEST_CHROME"); p != "" {
		return p
	}
	if f, err := local.Find(); err == nil {
		return f.Path
	}
	if os.Getenv("CI") == "true" {
		t.Fatal("no browser on CI: set OPENBASE_TEST_CHROME")
	}
	t.Skip("no browser: set OPENBASE_TEST_CHROME to run the browse command tests")
	return ""
}

// world is a daemon with the browse host, a fixture site, and the
// environment openbase b reads.
type world struct {
	t    *testing.T
	site string // host:port of the fixture site, as localhost
	out  string // a directory for files
	dir  string // the daemon's directory
	stop func() // stops the daemon
}

func newWorld(t *testing.T) *world {
	t.Helper()
	chrome := testChrome(t)
	// Unix socket paths are short (104-108 bytes): t.TempDir can be too long.
	dir, err := os.MkdirTemp("", "oblc")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBASE_LOCAL_DIR", dir)
	t.Setenv("OPENBASE_CHROME", chrome)
	t.Setenv("OPENBASE_SESSION", "")
	t.Setenv("OPENBASE_LOCAL_HEADED", "")
	t.Setenv("OPENBASE_LOCAL_PROFILE", "")
	t.Setenv("OPENBASE_TEST_CLICK", "")
	srv := httptest.NewServer(siteHandler())
	w := &world{t: t, site: strings.Replace(srv.Listener.Addr().String(), "127.0.0.1", "localhost", 1), out: t.TempDir(), dir: dir}
	w.start()
	t.Cleanup(func() {
		w.stop()
		srv.Close()
		_ = os.RemoveAll(dir)
	})
	return w
}

// start runs a daemon with the browse host in the world's directory.
func (w *world) start() {
	w.t.Helper()
	host := NewHost(w.dir, nil)
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- local.RunDaemon(ctx, local.DaemonOptions{Dir: w.dir, Grace: time.Second, Idle: time.Minute, Run: host.Run, Ready: func() { close(ready) }})
	}()
	select {
	case <-ready:
	case err := <-done:
		w.t.Fatalf("daemon: %v", err)
	}
	var once sync.Once
	w.stop = func() {
		once.Do(func() {
			host.Close()
			cancel()
			if err := <-done; err != nil {
				w.t.Logf("daemon: %v", err)
			}
		})
	}
}

// restart stops the daemon, and its browser, and starts a new one.
func (w *world) restart() {
	w.stop()
	w.start()
}

// siteHandler serves testdata/site, and a login that sets a lasting and a
// session cookie.
func siteHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.Dir("testdata/site")))
	mux.HandleFunc("POST /login", func(rw http.ResponseWriter, r *http.Request) {
		if r.FormValue("user") == "" {
			http.Error(rw, "no user", http.StatusBadRequest)
			return
		}
		http.SetCookie(rw, &http.Cookie{Name: "sid", Value: "fixture-" + r.FormValue("user"), Path: "/", MaxAge: 3600, HttpOnly: true})
		http.SetCookie(rw, &http.Cookie{Name: "tmp", Value: "1", Path: "/"})
		http.Redirect(rw, r, "/account.html", http.StatusSeeOther)
	})
	mux.HandleFunc("/whoami", func(rw http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("sid")
		if err != nil {
			_, _ = fmt.Fprint(rw, "nobody")
			return
		}
		_, _ = fmt.Fprint(rw, c.Value)
	})
	return mux
}

// b runs openbase b as one session and returns stdout, stderr and the exit
// code.
func (w *world) b(session string, args ...string) (string, string, int) {
	var out, errOut bytes.Buffer
	code := Main(context.Background(), append([]string{"--session", session}, args...), &out, &errOut)
	return strings.TrimRight(out.String(), "\n"), strings.TrimRight(errOut.String(), "\n"), code
}

// ok runs a command that must succeed and returns its output.
func (w *world) ok(session string, args ...string) string {
	w.t.Helper()
	out, errOut, code := w.b(session, args...)
	if code != 0 {
		w.t.Fatalf("b %v: exit %d\n%s\n%s", args, code, out, errOut)
	}
	return out
}

// fails runs a command that must fail and returns its error output.
func (w *world) fails(session string, args ...string) string {
	w.t.Helper()
	out, errOut, code := w.b(session, args...)
	if code == 0 {
		w.t.Fatalf("b %v: succeeded: %s", args, out)
	}
	return errOut
}

func contains(t *testing.T, what, got string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(got, s) {
			t.Fatalf("%s: %q not in:\n%s", what, s, got)
		}
	}
}

// ref finds the @eN of the snapshot line that contains what.
func ref(t *testing.T, snapshot, what string) string {
	t.Helper()
	for _, line := range strings.Split(snapshot, "\n") {
		if strings.Contains(line, what) {
			if m := regexp.MustCompile(`@e\d+`).FindString(line); m != "" {
				return m
			}
		}
	}
	t.Fatalf("no ref for %q in:\n%s", what, snapshot)
	return ""
}

// picture decodes an image file and returns its size.
func picture(t *testing.T, path string) image.Point {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return image.Pt(c.Width, c.Height)
}

func TestCommands(t *testing.T) {
	w := newWorld(t)
	const s = "cmds"
	home := w.site + "/"

	// Before the first page command the session has no browser.
	contains(t, "status", w.ok(s, "status"), "session: cmds (from --session)", "not started")

	// Navigate.
	contains(t, "goto", w.ok(s, "goto", home), "Navigated to http://"+home, "(200)", `"Fixture home"`)
	if got := w.ok(s, "url"); got != "http://"+home {
		t.Fatalf("url: %q", got)
	}
	if got := w.ok(s, "title"); got != "Fixture home" {
		t.Fatalf("title: %q", got)
	}

	// Read and act through refs.
	snap := w.ok(s, "snapshot", "-i")
	contains(t, "snapshot -i", snap, "Tab 1:", "@e1 ", `textbox "Name"`, `button "Greet"`)
	if strings.Contains(snap, "[ref=") {
		t.Fatalf("snapshot shows raw refs:\n%s", snap)
	}
	w.ok(s, "fill", ref(t, snap, `textbox "Name"`), "Ada")
	contains(t, "select", w.ok(s, "select", ref(t, snap, `combobox "Color"`), "blue"), "Selected")
	w.ok(s, "click", ref(t, snap, `button "Greet"`))
	if got := w.ok(s, "text", "#out"); got != "hello Ada blue" {
		t.Fatalf("text after the form: %q", got)
	}
	contains(t, "text", w.ok(s, "text"), "Plain text for the text command.")
	contains(t, "html", w.ok(s, "html", "#intro"), `<p id="intro">Plain text for the text command.</p>`)
	contains(t, "html ref", w.ok(s, "html", ref(t, snap, `button "Greet"`)), `<button id="go"`)
	w.ok(s, "hover", "#hover")
	w.ok(s, "wait", "#hovered", "--timeout", "3000")
	w.ok(s, "click", "#name")
	w.ok(s, "press", "Control+A")
	contains(t, "type", w.ok(s, "type", "Grace"), "Typed 5 characters")
	w.ok(s, "press", "Tab")
	if got := w.ok(s, "js", "document.getElementById('name').value"); got != "Grace" {
		t.Fatalf("type: %q", got)
	}
	if got := w.ok(s, "js", "1 + 2"); got != "3" {
		t.Fatalf("js: %q", got)
	}
	if got := w.ok(s, "js", "({a: [1, 'x']})"); got != `{"a":[1,"x"]}` {
		t.Fatalf("js object: %q", got)
	}
	script := filepath.Join(w.out, "count.js")
	if err := os.WriteFile(script, []byte("const n = document.querySelectorAll('button').length;\nn * 10"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := w.ok(s, "eval", script); got != "20" {
		t.Fatalf("eval: %q", got)
	}
	contains(t, "scroll", w.ok(s, "scroll"), "Scrolled bottom")
	contains(t, "scroll up", w.ok(s, "scroll", "up"), "Scrolled up")
	contains(t, "scroll to an element", w.ok(s, "scroll", "#intro"), "Scrolled #intro")
	contains(t, "wait ms", w.ok(s, "wait", "20"), "Waited 20ms")
	contains(t, "wait --load", w.ok(s, "wait", "--load"), "page loaded")
	w.ok(s, "wait", "--networkidle")
	contains(t, "wait timeout", w.fails(s, "wait", "#never", "--timeout", "300"), "#never")

	// Console errors and failed requests are captured.
	w.ok(s, "click", "#boom")
	w.ok(s, "wait", "200")
	contains(t, "console --errors", w.ok(s, "console", "--errors"), "[error] boom clicked", "async kaboom")
	if got := w.ok(s, "console", "--errors"); strings.Contains(got, "page ready") {
		t.Fatalf("console --errors shows a log line:\n%s", got)
	}
	contains(t, "console", w.ok(s, "console"), "[log] page ready")
	contains(t, "network --failed", w.ok(s, "network", "--failed"), "GET 404 image http://"+w.site+"/missing.png", "GET 404 fetch http://"+w.site+"/api/broken")
	contains(t, "network", w.ok(s, "network"), "GET 200 document http://"+home)
	contains(t, "console --clear", w.ok(s, "console", "--clear"), "cleared")
	if got := w.ok(s, "console", "--errors"); got != "no console errors" {
		t.Fatalf("after --clear: %q", got)
	}
	w.ok(s, "network", "--clear")
	if got := w.ok(s, "network"); got != "no requests" {
		t.Fatalf("after network --clear: %q", got)
	}
	contains(t, "perf", w.ok(s, "perf"), "ttfb", "lcp", "requests")

	// Captures write files that decode.
	shot := filepath.Join(w.out, "shot.png")
	contains(t, "screenshot", w.ok(s, "screenshot", shot), "Screenshot saved: "+shot)
	view := picture(t, shot)
	w.ok(s, "screenshot", filepath.Join(w.out, "full.png"), "--full")
	if full := picture(t, filepath.Join(w.out, "full.png")); full.Y <= view.Y {
		t.Fatalf("--full %v is not taller than the viewport %v", full, view)
	}
	w.ok(s, "screenshot", filepath.Join(w.out, "small.png"), "--viewport", "400x300")
	if got := picture(t, filepath.Join(w.out, "small.png")); got != image.Pt(400, 300) {
		t.Fatalf("--viewport 400x300: %v", got)
	}
	if got := w.ok(s, "js", "innerWidth"); got == "400" {
		t.Fatal("--viewport stayed after the screenshot")
	}
	snap = w.ok(s, "snapshot", "-i")
	w.ok(s, "screenshot", "--el", ref(t, snap, `button "Greet"`), filepath.Join(w.out, "el.png"))
	if el := picture(t, filepath.Join(w.out, "el.png")); el.X >= view.X || el.Y >= view.Y {
		t.Fatalf("--el %v is not smaller than the page %v", el, view)
	}
	ann := filepath.Join(w.out, "ann.png")
	contains(t, "snapshot -a", w.ok(s, "snapshot", "-i", "-a", "-o", ann), "annotated screenshot: "+ann, "refs boxed")
	picture(t, ann)
	if got := w.ok(s, "js", "document.getElementById('__openbase_annotations') === null"); got != "true" {
		t.Fatal("the annotation layer stayed on the page")
	}
	resp := filepath.Join(w.out, "resp") + string(filepath.Separator)
	contains(t, "responsive", w.ok(s, "responsive", resp), "mobile 375x812", "tablet 768x1024", "desktop 1280x720")
	for name, width := range map[string]int{"mobile": 375, "tablet": 768, "desktop": 1280} {
		if got := picture(t, filepath.Join(resp, name+".png")); got.X != width {
			t.Fatalf("responsive %s: %v", name, got)
		}
	}
	pdf := filepath.Join(w.out, "page.pdf")
	contains(t, "pdf", w.ok(s, "pdf", pdf), "PDF saved: "+pdf)
	if b, _ := os.ReadFile(pdf); !bytes.HasPrefix(b, []byte("%PDF")) {
		t.Fatal("pdf: not a PDF")
	}

	// snapshot -D shows what changed since the last snapshot.
	w.ok(s, "snapshot")
	if got := w.ok(s, "snapshot", "-D"); got != "no changes since the previous snapshot" {
		t.Fatalf("unchanged -D: %q", got)
	}
	w.ok(s, "js", "document.getElementById('out').textContent = 'changed text'")
	diff := w.ok(s, "snapshot", "-D")
	contains(t, "-D after a change", diff, "--- previous", "+++ current", "+", "changed text")

	// The compact view's refs work like the others.
	compact := w.ok(s, "snapshot", "-c")
	contains(t, "click a ref of snapshot -c", w.ok(s, "click", ref(t, compact, "button Greet")), "Clicked @e")

	// Refs: unknown, stale after navigation, and from another tab.
	snap = w.ok(s, "snapshot", "-i")
	link := ref(t, snap, `link "Next page"`)
	contains(t, "unknown ref", w.fails(s, "click", "@e999"), "@e999 is not a ref on this page", "openbase b snapshot")
	contains(t, "not a ref", w.fails(s, "click", "@x1"), "refs are @eN and @cN")
	contains(t, "click a link", w.ok(s, "click", link), "-> http://"+w.site+"/next.html", "refs from before are stale")
	contains(t, "stale ref", w.fails(s, "click", link), link+" is stale", "openbase b snapshot")
	contains(t, "back", w.ok(s, "back"), "Back to http://"+home)
	contains(t, "forward", w.ok(s, "forward"), "Forward to http://"+w.site+"/next.html")
	contains(t, "reload", w.ok(s, "reload"), "Reloaded http://"+w.site+"/next.html")

	// Tabs.
	contains(t, "newtab", w.ok(s, "newtab", home), "Opened tab 2:", "(200)")
	tabs := w.ok(s, "tabs")
	contains(t, "tabs", tabs, "  1  http://"+w.site+"/next.html", "* 2  http://"+home)
	contains(t, "first -D in a new tab", w.ok(s, "snapshot", "-D"), "baseline")
	homeSnap := w.ok(s, "snapshot", "-i")
	w.ok(s, "tab", "1")
	contains(t, "ref from another tab", w.fails(s, "click", ref(t, homeSnap, `button "Greet"`)), "is a ref from tab 2", "openbase b tab 2")
	contains(t, "closetab", w.ok(s, "closetab", "2"), "Closed tab 2; active tab is 1")
	if got := w.ok(s, "tabs"); strings.Count(got, "\n") != 0 {
		t.Fatalf("tabs after closetab: %q", got)
	}

	// Viewport, cookies, JSON.
	w.ok(s, "viewport", "500x400")
	if got := w.ok(s, "js", "innerWidth + 'x' + innerHeight"); got != "500x400" {
		t.Fatalf("viewport: %q", got)
	}
	w.ok(s, "viewport", "reset")
	w.ok(s, "js", "document.cookie = 'flavor=oat; path=/'")
	cookies := w.ok(s, "cookies")
	contains(t, "cookies", cookies, "flavor  localhost/", "(value: 3 chars)", "values hidden")
	if strings.Contains(cookies, "oat") {
		t.Fatalf("cookies shows a value without --values:\n%s", cookies)
	}
	contains(t, "cookies --values", w.ok(s, "cookies", "--values"), "= oat")
	var js struct {
		OK     bool `json:"ok"`
		Result struct {
			URL string `json:"url"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(w.ok(s, "--json", "url")), &js); err != nil || !js.OK || js.Result.URL != "http://"+w.site+"/next.html" {
		t.Fatalf("--json url: %+v %v", js, err)
	}

	// Errors say what to do next.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := l.Addr().String()
	_ = l.Close()
	contains(t, "refused", w.fails(s, "goto", closed), "ERR_CONNECTION_REFUSED", "nothing is listening there")
	contains(t, "usage", w.fails(s, "fill"), "usage: openbase b fill")
	if _, errOut, code := w.b(s, "frobnicate"); code != 2 || !strings.Contains(errOut, "openbase b help") {
		t.Fatalf("unknown command: %d %q", code, errOut)
	}

	contains(t, "status", w.ok(s, "status"), "session: cmds", "headless", "tabs: 1")
	contains(t, "stop", w.ok(s, "stop"), "Stopped session cmds")
	contains(t, "stop again", w.ok(s, "stop"), "No session cmds")
}

// Three callers at once each get their own tabs, cookies and storage.
func TestSessionsAreIsolated(t *testing.T) {
	w := newWorld(t)
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for i := 1; i <= 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := fmt.Sprintf("agent-%d", i)
			run := func(args ...string) (string, error) {
				out, errOut, code := w.b(s, args...)
				if code != 0 {
					return "", fmt.Errorf("%s %v: %s", s, args, errOut)
				}
				return out, nil
			}
			steps := [][]string{
				{"goto", fmt.Sprintf("%s/?caller=%d", w.site, i)},
				{"js", fmt.Sprintf("document.cookie = 'who=%d; path=/'; localStorage.setItem('who', '%d'); 'set'", i, i)},
				{"fill", "#name", s},
			}
			for _, st := range steps {
				if _, err := run(st...); err != nil {
					errs <- err
					return
				}
			}
			checks := map[string][]string{
				"cookies": {"cookies", "--values"},
				"storage": {"js", "localStorage.getItem('who')"},
				"input":   {"js", "document.getElementById('name').value"},
				"tabs":    {"tabs"},
			}
			want := map[string]string{
				"cookies": fmt.Sprintf("= %d", i), "storage": fmt.Sprintf("%d", i), "input": s,
			}
			got, err := run("url")
			if err != nil || !strings.HasSuffix(got, fmt.Sprintf("caller=%d", i)) {
				errs <- fmt.Errorf("%s url: %q %w", s, got, err)
				return
			}
			for name, args := range checks {
				got, err := run(args...)
				if err != nil {
					errs <- err
					return
				}
				switch name {
				case "tabs":
					if strings.Count(got, "\n") != 0 {
						errs <- fmt.Errorf("%s sees other tabs:\n%s", s, got)
					}
				case "cookies":
					if strings.Count(got, "who") != 1 || !strings.Contains(got, want[name]) {
						errs <- fmt.Errorf("%s cookies:\n%s", s, got)
					}
				default:
					if got != want[name] {
						errs <- fmt.Errorf("%s %s: %q, want %q", s, name, got, want[name])
					}
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	out := w.ok("agent-1", "status")
	contains(t, "status", out, "3 session(s)")
	// Stopping one session leaves the others working.
	w.ok("agent-1", "stop")
	contains(t, "after another stopped", w.ok("agent-2", "url"), "caller=2")
	contains(t, "a stopped session starts fresh", w.ok("agent-1", "tabs"), "about:blank")
}

// A browser that crashes starts again on the next command, which says so.
func TestBrowserCrashRestarts(t *testing.T) {
	w := newWorld(t)
	const s = "crash"
	w.ok(s, "goto", w.site+"/")
	var st struct {
		Result struct {
			Pid int `json:"browserPid"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(w.ok(s, "--json", "status")), &st); err != nil || st.Result.Pid == 0 {
		t.Fatalf("status: %+v %v", st, err)
	}
	if err := syscall.Kill(st.Result.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for syscall.Kill(st.Result.Pid, 0) == nil && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond) // the daemon reaps it
	var out string
	for attempt := 0; ; attempt++ {
		o, errOut, code := w.b(s, "goto", w.site+"/next.html")
		if code == 0 {
			out = o
			break
		}
		// A command already in flight when the browser died may fail once.
		if attempt > 0 {
			t.Fatalf("after the crash: %s", errOut)
		}
		contains(t, "first command after the crash", errOut, "run the command again")
	}
	contains(t, "after the crash", out, "the browser had closed", "Navigated to http://"+w.site+"/next.html")
	if got := w.ok(s, "title"); got != "Fixture next" {
		t.Fatalf("title after the restart: %q", got)
	}
}

// A tab whose page crashes every time it loads can be sent elsewhere: goto
// does not load the crashing page again before it navigates.
func TestGotoLeavesACrashingPage(t *testing.T) {
	w := newWorld(t)
	// A Chromium with a small JavaScript heap, so the page below runs out of
	// it at once, the way an out-of-memory kill takes a tab. It cannot dump
	// core: on a host whose kernel.core_pattern pipes to systemd-coredump (as
	// on GitHub's Ubuntu runners), the crashed renderer is streamed to that
	// handler first, which on CI took four minutes and wrote gigabytes, and
	// the writeback stalled the Docker tests running beside this one.
	wrapper := filepath.Join(t.TempDir(), "chrome")
	script := "#!/bin/sh\nulimit -c 0\nexec '" + testChrome(t) + "' --js-flags=--max-old-space-size=32 \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil { // #nosec G306 -- the test's own launcher script
		t.Fatal(err)
	}
	t.Setenv("OPENBASE_CHROME", wrapper)
	const s = "crashloop"
	w.b(s, "goto", "data:text/html,<title>hog</title><script>const a=[];for(;;)a.push(new Array(1e5).fill(Math.random()))</script>")
	out, errOut, code := w.b(s, "goto", "data:text/html,<title>after</title><h1>Still here</h1>")
	if code != 0 {
		t.Fatalf("goto after the crashing page: exit %d\n%s\n%s", code, out, errOut)
	}
	contains(t, "goto after the crashing page", out+"\n"+errOut, "crashed (", "not reloaded, since this call opens data:text/html,<title>after</title>")
	if got := w.ok(s, "title"); got != "after" {
		t.Fatalf("title: %q", got)
	}
}
