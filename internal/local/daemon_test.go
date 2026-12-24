// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package local

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

// testChrome is the browser for real-browser tests: OPENBASE_TEST_CHROME,
// else what Find finds. Without one they skip, except on CI.
func testChrome(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("OPENBASE_TEST_CHROME"); p != "" {
		return p
	}
	if f, err := Find(); err == nil {
		return f.Path
	}
	if os.Getenv("CI") == "true" {
		t.Fatal("no browser on CI: set OPENBASE_TEST_CHROME")
	}
	t.Skip("no browser: set OPENBASE_TEST_CHROME to run the local browser tests")
	return ""
}

// startDaemon runs a daemon in this process on a temporary directory.
func startDaemon(t *testing.T, o DaemonOptions) (dir string, stop func()) {
	t.Helper()
	// Unix socket paths are short (104-108 bytes): t.TempDir can be too long.
	dir, err := os.MkdirTemp("", "obl")
	if err != nil {
		t.Fatal(err)
	}
	o.Dir = dir
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	o.Ready = func() { close(ready) }
	done := make(chan error, 1)
	go func() { done <- RunDaemon(ctx, o) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("daemon: %v", err)
	}
	stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Logf("daemon: %v", err)
		}
		_ = os.RemoveAll(dir)
	})
	t.Cleanup(stop)
	return dir, stop
}

func noSpawn(string) error { return fmt.Errorf("the test runs the daemon") }

// Three clients share one browser, each in its own browser context: one
// client's navigation, closed tabs, cookies and dropped connection do not
// touch the others.
func TestDaemonIsolatesClients(t *testing.T) {
	chrome := testChrome(t)
	pages := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, "<title>page %s</title><h1>%s</h1>", r.URL.Path, r.URL.Path)
	}))
	defer pages.Close()
	dir, _ := startDaemon(t, DaemonOptions{Grace: 200 * time.Millisecond, Idle: time.Minute})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	type client struct {
		c *Client
		b *browser.Browser
	}
	var cs []client
	var pid int
	for i := range 3 {
		c, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: noSpawn})
		if err != nil {
			t.Fatal(err)
		}
		rep, err := c.Lease(ctx, DefaultProfile, false, chrome)
		if err != nil {
			t.Fatalf("lease %d: %v", i, err)
		}
		if pid == 0 {
			pid = rep.Pid
		} else if rep.Pid != pid {
			t.Fatalf("client %d got browser pid %d, want the shared %d", i, rep.Pid, pid)
		}
		b, err := browser.ConnectContext(ctx, "c", rep.Endpoint, nil)
		if err != nil {
			t.Fatal(err)
		}
		cs = append(cs, client{c, b})
	}
	defer func() {
		for _, x := range cs {
			x.b.Close()
			x.c.Close()
		}
	}()
	navigate := func(i int, path string) {
		t.Helper()
		if _, err := cs[i].b.Navigate(ctx, "", pages.URL+path, 20*time.Second); err != nil {
			t.Fatalf("client %d navigate %s: %v", i, path, err)
		}
	}
	urls := func(i int) []string {
		cs[i].b.RefreshTabs(ctx)
		tabs, _ := cs[i].b.Tabs()
		var out []string
		for _, tab := range tabs {
			out = append(out, strings.TrimPrefix(tab.URL, pages.URL))
		}
		slices.Sort(out)
		return out
	}
	// Concurrent navigation, one page each.
	done := make(chan struct{}, 3)
	for i := range 3 {
		go func() {
			defer func() { done <- struct{}{} }()
			navigate(i, fmt.Sprintf("/client%d", i))
		}()
	}
	for range 3 {
		<-done
	}
	for i := range 3 {
		if got := urls(i); !slices.Equal(got, []string{fmt.Sprintf("/client%d", i)}) {
			t.Fatalf("client %d sees tabs %v", i, got)
		}
	}
	// Cookies stay in their context.
	if _, err := cs[0].b.Evaluate(ctx, "", "document.cookie = 'who=zero; path=/'"); err != nil {
		t.Fatal(err)
	}
	if v, err := cs[1].b.Evaluate(ctx, "", "document.cookie"); err != nil || strings.Contains(string(v), "zero") {
		t.Fatalf("client 1 sees client 0's cookie: %s %v", v, err)
	}

	// Client 1 opens a second tab and closes its first.
	tabs, _ := cs[1].b.Tabs()
	second, err := cs[1].b.NewTab(ctx, pages.URL+"/client1-b")
	if err != nil {
		t.Fatal(err)
	}
	if err := cs[1].b.CloseTab(ctx, tabs[0].ID); err != nil {
		t.Fatal(err)
	}
	_ = second
	// Client 2 drops its connections without releasing anything, as a
	// crashed process does.
	cs[2].b.Close()
	cs[2].c.Close()
	time.Sleep(time.Second)

	if got := urls(0); !slices.Equal(got, []string{"/client0"}) {
		t.Fatalf("after the others closed tabs and dropped, client 0 sees %v", got)
	}
	navigate(0, "/client0-again")
	if got := urls(1); !slices.Equal(got, []string{"/client1-b"}) {
		t.Fatalf("client 1 sees %v", got)
	}
	navigate(1, "/client1-again")
	if v, err := cs[0].b.Evaluate(ctx, "", "document.cookie"); err != nil || !strings.Contains(string(v), "zero") {
		t.Fatalf("client 0 lost its cookie: %s %v", v, err)
	}
	st, err := cs[0].c.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Browsers) != 1 || st.Browsers[0].Pid != pid || st.Browsers[0].Leases != 2 {
		t.Fatalf("status after a client dropped: %+v", st)
	}

	// The last lease ends: the browser closes after the grace period.
	for _, x := range cs[:2] {
		x.b.Close()
		x.c.Close()
	}
	cs = nil
	deadline := time.Now().Add(15 * time.Second)
	for processAlive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("browser %d still runs with no lease", pid)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// A browser that crashes starts again on the next lease.
func TestDaemonRestartsACrashedBrowser(t *testing.T) {
	chrome := testChrome(t)
	dir, _ := startDaemon(t, DaemonOptions{Grace: time.Second, Idle: time.Minute})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	c, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: noSpawn})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rep, err := c.Lease(ctx, DefaultProfile, false, chrome)
	if err != nil {
		t.Fatal(err)
	}
	p, err := os.FindProcess(rep.Pid)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Kill()
	deadline := time.Now().Add(10 * time.Second)
	// The daemon sees the exit once it has reaped the process.
	for time.Now().Before(deadline) {
		st, err := c.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(st.Browsers) == 0 { // status lists live browsers only
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	again, err := c.Lease(ctx, DefaultProfile, false, chrome)
	if err != nil {
		t.Fatal(err)
	}
	if again.Pid == rep.Pid || !again.Started {
		t.Fatalf("after the crash: %+v", again)
	}
	st, _ := c.Status(ctx)
	if st.Browsers[0].Leases != 1 {
		t.Fatalf("asking again added a lease: %+v", st.Browsers)
	}
}

// A daemon finds one already serving the socket and leaves it, and
// replaces a socket file a crashed daemon left behind.
func TestDaemonSocket(t *testing.T) {
	dir, _ := startDaemon(t, DaemonOptions{Idle: time.Minute})
	if err := RunDaemon(t.Context(), DaemonOptions{Dir: dir}); !errors.Is(err, ErrDaemonRunning) {
		t.Fatalf("second daemon: %v", err)
	}
	stale, err := os.MkdirTemp("", "obl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(stale) }()
	writeFile(t, mustSocket(t, stale), "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ready := make(chan struct{})
	go func() { _ = RunDaemon(ctx, DaemonOptions{Dir: stale, Ready: func() { close(ready) }}) }()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("the daemon did not replace a stale socket file")
	}
	c, err := Dial(ctx, ClientOptions{Dir: stale, NoSpawn: true})
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	// Idle: with no client, the daemon exits by itself.
	idleDir, err := os.MkdirTemp("", "obl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(idleDir) }()
	start := time.Now()
	if err := RunDaemon(t.Context(), DaemonOptions{Dir: idleDir, Idle: 300 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("the idle daemon did not exit")
	}
	if _, err := os.Stat(filepath.Join(idleDir, "openbase.sock")); err == nil {
		t.Fatal("the socket file outlived the daemon")
	}
}

// A local directory too long for a socket path (a long home in CI or a
// sandbox) still works end to end: the daemon listens on a short socket,
// Dial finds it, and a real browser loads a page through it.
func TestDaemonLongDir(t *testing.T) {
	chrome := testChrome(t)
	pages := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, "<title>long dir</title><h1>ok</h1>")
	}))
	defer pages.Close()
	base, err := os.MkdirTemp("", "obl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(base) }()
	dir := filepath.Join(base, strings.Repeat("a-long-directory-name/", 7), "local")
	if len(dir) < 150 {
		t.Fatalf("test dir is %d bytes", len(dir))
	}
	socket := mustSocket(t, dir)
	if strings.HasPrefix(socket, dir) {
		t.Fatalf("socket %s is in the long directory", socket)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	dctx, stop := context.WithCancel(ctx)
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- RunDaemon(dctx, DaemonOptions{Dir: dir, Grace: time.Second, Idle: time.Minute, Ready: func() { close(ready) }})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("daemon: %v", err)
	}
	c, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: noSpawn})
	if err != nil {
		t.Fatal(err)
	}
	st, err := c.Status(ctx)
	if err != nil || st.Socket != socket {
		t.Fatalf("status: %+v %v, want socket %s", st, err, socket)
	}
	rep, err := c.Lease(ctx, DefaultProfile, false, chrome)
	if err != nil {
		t.Fatal(err)
	}
	b, err := browser.ConnectContext(ctx, "t", rep.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Navigate(ctx, "", pages.URL+"/", 20*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, title, _, _ := b.Page(ctx, ""); title != "long dir" {
		t.Fatalf("page title %q", title)
	}
	b.Close()
	c.Close()
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Fatalf("the socket outlived the daemon: %v", err)
	}
}

func processAlive(pid int) bool {
	return exec.Command("kill", "-0", fmt.Sprint(pid)).Run() == nil
}
