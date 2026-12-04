// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The local browser holds form POSTs as the person's policy says, in
// every browser context: an MCP session's, whatever its safeActions ask,
// and openbase b's. The agent can list and refuse, but neither its MCP
// tools nor openbase b approve decide: openbase b approve and reject open a
// confirmation page on the screen, which a test may only reject. A tab
// opened with a held URL does not fetch it.
func TestLocalSafeActions(t *testing.T) {
	e := newLocalEnv(t)
	// Holds are the person's to turn on: without this file nothing is held.
	for _, kv := range e.env {
		if dir, ok := strings.CutPrefix(kv, "OPENBASE_LOCAL_DIR="); ok {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "safe-actions.json"), []byte(`{"mode":"hold"}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	screen := os.Getenv("DISPLAY") != ""
	var sent, heldGets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.Method == http.MethodPost {
			_ = r.ParseForm()
			sent.Add(1)
			_, _ = fmt.Fprintf(w, "<title>Sent</title><h1>Sent %s</h1>", r.FormValue("item"))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/held") {
			heldGets.Add(1)
		}
		_, _ = fmt.Fprint(w, `<title>Shop</title><form method="post" action="/buy"><input name="item" value="lamp"><button>Buy</button></form>`)
	}))
	t.Cleanup(srv.Close)
	a, _ := e.start()
	b := func(click string, args ...string) (string, error) {
		cmd := exec.Command(e.bin, append([]string{"b"}, args...)...)
		cmd.Env = append(append([]string(nil), e.env...), "OPENBASE_TEST_CLICK="+click)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// Everything the agent may ask to loosen is ignored, and it is told so.
	out := a.ok("session_create", map[string]any{"safeActions": map[string]any{"mode": "hold", "mcpApprove": true, "onTimeout": "approve",
		"rules": []any{map[string]any{"action": "allow", "methods": []string{"POST"}}, map[string]any{"action": "hold", "methods": []string{"GET"}, "url": "*://*/held*"}}}})
	t.Logf("session_create: %s", out)
	for _, want := range []string{"mcpApprove was not applied", "onTimeout approve was not applied", "allow rules release nothing", "they are rejected"} {
		if !strings.Contains(out, want) {
			t.Fatalf("session_create does not say %q: %s", want, out)
		}
	}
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

	t.Logf("click: %s", buy())
	list := a.ok("list_pending_actions", nil)
	id := held.FindString(list)
	if id == "" || !strings.Contains(list, "POST") || !strings.Contains(list, "/buy") {
		t.Fatalf("list_pending_actions: %s", list)
	}
	if text, res := a.call("approve_action", map[string]any{"actionId": id}); !res.IsError || !strings.Contains(text, "approve_action is off") {
		t.Fatalf("the MCP client approved: %s", text)
	}
	if text, res := a.call("decide_action", map[string]any{"actionId": id, "decision": "approve"}); !res.IsError {
		t.Fatalf("decide_action approved: %s", text)
	}
	// openbase b approve does not decide on its own: the test hook cannot
	// click Send it.
	if text, err := b("allow", "approve", id); err == nil {
		t.Fatalf("openbase b approve decided with no person: %s", text)
	} else {
		t.Logf("openbase b approve with OPENBASE_TEST_CLICK=allow: %s", text)
		if screen && !strings.Contains(text, "can only be rejected") {
			t.Fatalf("openbase b approve: %s", text)
		}
	}
	time.Sleep(time.Second)
	if sent.Load() != 0 {
		t.Fatal("the POST was sent without a person's decision")
	}
	if pending, err := b("", "pending"); err != nil || !strings.Contains(pending, id) || !strings.Contains(pending, "item") {
		t.Fatalf("openbase b pending: %v\n%s", err, pending)
	}
	if screen {
		rejected, err := b("reject", "reject", id, "--reason", "not now")
		if err != nil || !strings.Contains(rejected, "Rejected "+id+" by the person") {
			t.Fatalf("openbase b reject: %v\n%s", err, rejected)
		}
		t.Logf("openbase b reject: %s", rejected)
		if all, err := b("", "pending", "--all"); err != nil || !strings.Contains(all, "not now") || !strings.Contains(all, "person (on-screen confirmation)") {
			t.Fatalf("pending --all: %v %s", err, all)
		}
	} else {
		r := a.ok("reject_action", map[string]any{"actionId": id})
		if !strings.Contains(r, "rejected "+id) {
			t.Fatalf("reject_action: %s", r)
		}
	}
	time.Sleep(500 * time.Millisecond)
	if sent.Load() != 0 {
		t.Fatal("a rejected POST was sent")
	}
	if s := a.ok("snapshot", nil); !strings.Contains(s, "Request blocked") {
		t.Fatalf("after reject: %s", s)
	}

	// A tab opened with a URL the session holds GETs of does not fetch it.
	opened, _ := a.call("tabs", map[string]any{"action": "open", "url": srv.URL + "/held"})
	t.Logf("tabs open: %s", opened)
	deadline := time.Now().Add(10 * time.Second)
	var get string
	for get == "" && time.Now().Before(deadline) {
		if l := a.ok("list_pending_actions", nil); strings.Contains(l, "/held") {
			get = l
		}
		time.Sleep(200 * time.Millisecond)
	}
	if get == "" || heldGets.Load() != 0 {
		t.Fatalf("tabs open with a held URL: fetched %d times, pending %q", heldGets.Load(), get)
	}

	// openbase b's own sessions are held too.
	if _, err := b("", "--session", "sb", "goto", srv.URL+"/"); err != nil {
		t.Fatal(err)
	}
	snap, _ := b("", "--session", "sb", "snapshot", "-i")
	ref := regexp.MustCompile(`@(e\d+) button "Buy"`).FindStringSubmatch(snap)
	if ref == nil {
		t.Fatalf("no Buy button in openbase b snapshot:\n%s", snap)
	}
	clicked, err := b("", "--session", "sb", "click", "@"+ref[1])
	t.Logf("openbase b click: %v %s", err, clicked)
	deadline = time.Now().Add(10 * time.Second)
	var bheld, last string
	for bheld == "" && time.Now().Before(deadline) {
		p, err := b("", "pending", "--all")
		last = fmt.Sprint(p, err)
		if strings.Contains(p, "no MCP session claimed") {
			bheld = p
		}
		time.Sleep(200 * time.Millisecond)
	}
	if bheld == "" || sent.Load() != 0 {
		t.Fatalf("openbase b's POST: sent %d, pending:\n%s", sent.Load(), last)
	}
	t.Logf("openbase b pending:\n%s", bheld)

	// Releasing the session gives its context back to the person's policy:
	// the tools still work, and the POST is still held.
	a.ok("session_release", nil)
	if text, res := a.call("list_pending_actions", nil); res.IsError {
		t.Fatalf("list_pending_actions after release: %s", text)
	}
	t.Logf("after release: %s", a.ok("list_pending_actions", nil))
	buy()
	time.Sleep(time.Second)
	if sent.Load() != 0 {
		t.Fatal("after session_release a POST was sent")
	}
}
