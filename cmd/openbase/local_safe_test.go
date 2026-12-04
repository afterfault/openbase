// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A local session with safe actions holds a form POST until the person at
// the machine decides it with openbase b: approve sends it unchanged,
// reject sends nothing and shows the blocked page. The MCP client sees the
// same records, cannot approve, and hears what became of them.
func TestLocalSafeActions(t *testing.T) {
	e := newLocalEnv(t)
	var sent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.Method == http.MethodPost {
			_ = r.ParseForm()
			sent.Add(1)
			_, _ = fmt.Fprintf(w, "<title>Sent</title><h1>Sent %s</h1>", r.FormValue("item"))
			return
		}
		_, _ = fmt.Fprint(w, `<title>Shop</title><form method="post" action="/buy"><input name="item" value="lamp"><button>Buy</button></form>`)
	}))
	t.Cleanup(srv.Close)
	a, _ := e.start()
	b := func(args ...string) (string, error) {
		cmd := exec.Command(e.bin, append([]string{"b"}, args...)...)
		cmd.Env = e.env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	out := a.ok("session_create", map[string]any{"safeActions": map[string]any{"mode": "hold"}})
	t.Logf("session_create: %s", out)
	buy := func() string {
		a.ok("navigate", map[string]any{"url": srv.URL + "/"})
		ref := localRef(a.ok("snapshot", nil), "button", "Buy")
		if ref == "" {
			t.Fatal("no Buy button")
		}
		text, _ := a.call("click", map[string]any{"ref": ref})
		return text
	}
	held := regexp.MustCompile(`act_[0-9a-f]+`)

	click := buy()
	t.Logf("click: %s", click)
	if sent.Load() != 0 {
		t.Fatal("the POST was sent before a decision")
	}
	list := a.ok("list_pending_actions", nil)
	id := held.FindString(list)
	if id == "" || !strings.Contains(list, "POST") || !strings.Contains(list, "/buy") {
		t.Fatalf("list_pending_actions: %s", list)
	}
	pending, err := b("pending")
	if err != nil || !strings.Contains(pending, id) || !strings.Contains(pending, "item") {
		t.Fatalf("openbase b pending: %v\n%s", err, pending)
	}
	t.Logf("openbase b pending:\n%s", pending)
	if text, res := a.call("approve_action", map[string]any{"actionId": id}); !res.IsError {
		t.Fatalf("the MCP client approved: %s", text)
	}
	approved, err := b("approve", id)
	if err != nil || !strings.Contains(approved, "Approved "+id) {
		t.Fatalf("openbase b approve: %v\n%s", err, approved)
	}
	t.Logf("openbase b approve: %s", approved)
	deadline := time.Now().Add(10 * time.Second)
	for sent.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if sent.Load() != 1 {
		t.Fatalf("approved POST sent %d times", sent.Load())
	}
	if again, err := b("approve", id); err != nil || !strings.Contains(again, "already approved") {
		t.Fatalf("approve twice: %v %s", err, again)
	}
	note := a.ok("snapshot", nil)
	if !strings.Contains(note, id) {
		t.Fatalf("the next call does not report the decision: %s", note)
	}

	buy()
	id2 := held.FindString(a.ok("list_pending_actions", nil))
	if id2 == "" || id2 == id {
		t.Fatal("second POST not held")
	}
	rejected, err := b("reject", id2, "--reason", "not now")
	if err != nil || !strings.Contains(rejected, "Rejected "+id2) {
		t.Fatalf("openbase b reject: %v\n%s", err, rejected)
	}
	t.Logf("openbase b reject: %s", rejected)
	time.Sleep(time.Second)
	if sent.Load() != 1 {
		t.Fatal("a rejected POST was sent")
	}
	if s := a.ok("snapshot", nil); !strings.Contains(s, "Request blocked") {
		t.Fatalf("after reject: %s", s)
	}
	if all, err := b("pending", "--all"); err != nil || !strings.Contains(all, "not now") {
		t.Fatalf("pending --all: %v %s", err, all)
	}

	// Without safe actions nothing is held, and the tools say so.
	a.ok("session_release", nil)
	if text, res := a.call("list_pending_actions", nil); !res.IsError {
		t.Fatalf("list_pending_actions without safe actions: %s", text)
	}
}
