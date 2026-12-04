// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package localsafe

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/onscreen"
)

// hits counts the requests a test site got, by method and path.
type hits struct {
	mu sync.Mutex
	n  map[string]int
}

func (h *hits) get(k string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n[k]
}

// guardedDaemon runs a daemon in this process whose browsers are guarded
// by r, and a site to post to.
func guardedDaemon(t *testing.T, policy string) (r *Registry, c *local.Client, chrome string, site *httptest.Server, got *hits) {
	t.Helper()
	chrome = os.Getenv("OPENBASE_TEST_CHROME")
	if chrome == "" {
		t.Skip("no browser: set OPENBASE_TEST_CHROME")
	}
	dir, err := os.MkdirTemp("", "obg") // socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if policy != "" {
		if err := writePolicy(dir, policy); err != nil {
			t.Fatal(err)
		}
	}
	got = &hits{n: map[string]int{}}
	site = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		got.mu.Lock()
		got.n[q.Method+" "+q.URL.Path]++
		got.mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, "<title>%s</title><form method=post action=/submit><input name=q value=hello></form>", q.URL.Path)
	}))
	t.Cleanup(site.Close)
	r = NewRegistry(dir)
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- local.RunDaemon(ctx, local.DaemonOptions{Dir: dir, Grace: time.Second, Idle: time.Minute, Ready: func() { close(ready) },
			Safe: r.Serve, Left: r.Left, Guard: r.Guard})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Logf("daemon: %v", err)
		}
		r.Close()
	})
	c, err = local.Dial(ctx, local.ClientOptions{Dir: dir, NoSpawn: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return r, c, chrome, site, got
}

// pendingSoon waits for n pending records.
func pendingSoon(t *testing.T, r *Registry, n int) []Listed {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		l := r.List(contract.ActionPending)
		if len(l) >= n {
			return l
		}
		if time.Now().After(deadline) {
			t.Fatalf("want %d pending, have %+v", n, l)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A client that claims nothing (as openbase b's sessions do) is held as
// the person's policy says; a person's approve on the screen sends it.
// A session's GET rule holds the first document of a tab opened with a
// URL: the browser session's interception pauses it before auto-attach
// reaches the new tab.
func TestGuardHoldsEveryContext(t *testing.T) {
	r, c, chrome, site, got := guardedDaemon(t, `{"mode":"hold"}`)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	rep, err := c.Lease(ctx, local.DefaultProfile, false, chrome)
	if err != nil {
		t.Fatal(err)
	}
	b, err := browser.ConnectContext(ctx, "c", rep.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := b.Navigate(ctx, "", site.URL+"/form", 20*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Evaluate(ctx, "", "document.forms[0].submit(), 1"); err != nil {
		t.Fatal(err)
	}
	l := pendingSoon(t, r, 1)
	if l[0].Method != "POST" || !strings.HasSuffix(l[0].URL, "/submit") || l[0].Owner != unclaimed {
		t.Fatalf("held: %+v", l)
	}
	time.Sleep(500 * time.Millisecond)
	if n := got.get("POST /submit"); n != 0 {
		t.Fatalf("the unclaimed context's POST was sent %d times while held", n)
	}
	r.Confirm = func(context.Context, string, onscreen.ConfirmRequest) (onscreen.ConfirmAnswer, error) {
		return onscreen.ConfirmAnswer{Decision: "approve", How: "approve"}, nil
	}
	if a, err := r.Decide(ctx, l[0].ID, "test", "", ""); err != nil || a.Status != contract.ActionApproved {
		t.Fatalf("approve: %+v %v", a, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for got.get("POST /submit") != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("the approved POST was not sent; records %+v; hits %v", r.List(""), got.n)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// A session claims the context and holds GETs of /held too.
	sr, err := c.Safe(ctx, &local.SafeRequest{Do: "enable", Context: b.BrowserContext(), Session: "local", Owner: "test", Settings: &contract.SafeActions{Mode: "hold",
		Rules: []contract.SafeRule{{Action: "hold", Methods: []string{"GET"}, URL: "*://*/held*"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.NewTab(ctx, site.URL+"/held"); err != nil {
		t.Logf("new tab: %v", err)
	}
	l = pendingSoon(t, r, 1)
	if l[0].Method != "GET" || !strings.HasSuffix(l[0].URL, "/held") || l[0].Owner != "test" {
		t.Fatalf("held: %+v", l)
	}
	time.Sleep(500 * time.Millisecond)
	if n := got.get("GET /held"); n != 0 {
		t.Fatalf("a tab opened with a held URL fetched it %d times", n)
	}
	if lr, err := c.Safe(ctx, &local.SafeRequest{Do: "list", Hold: sr.Hold, Status: contract.ActionPending}); err != nil || len(lr.Actions) != 1 {
		t.Fatalf("session list: %+v %v", lr, err)
	}
}

// When the interceptor's connection drops while the daemon runs on, the
// daemon kills the browser before the interceptor detaches: the held POST
// is never sent, and its record is closed as failed.
func TestGuardDropKillsTheBrowser(t *testing.T) {
	r, c, chrome, site, got := guardedDaemon(t, `{"mode":"hold"}`)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	rep, err := c.Lease(ctx, local.DefaultProfile, false, chrome)
	if err != nil {
		t.Fatal(err)
	}
	b, err := browser.ConnectContext(ctx, "c", rep.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := b.Navigate(ctx, "", site.URL+"/form", 20*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Evaluate(ctx, "", "document.forms[0].submit(), 1"); err != nil {
		t.Fatal(err)
	}
	pendingSoon(t, r, 1)
	r.mu.Lock()
	g := r.guards[local.DefaultProfile]
	r.mu.Unlock()
	g.raw.Close() // the interceptor's end of its daemon connection drops
	deadline := time.Now().Add(10 * time.Second)
	for syscall.Kill(rep.Pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("browser %d still runs after its interceptor dropped", rep.Pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(time.Second)
	if n := got.get("POST /submit"); n != 0 {
		t.Fatalf("the held POST was sent %d times", n)
	}
	l := r.List("")
	if len(l) != 1 || l[0].Status != contract.ActionGone || l[0].Outcome != "failed" {
		t.Fatalf("records: %+v", l)
	}
	// The next lease starts a new browser, guarded again.
	again, err := c.Lease(ctx, local.DefaultProfile, false, chrome)
	if err != nil || again.Pid == rep.Pid {
		t.Fatalf("lease after the drop: %+v %v", again, err)
	}
}
