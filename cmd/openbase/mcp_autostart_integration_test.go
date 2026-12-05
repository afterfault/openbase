// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/store"
)

var startedPattern = regexp.MustCompile(`Started session ([0-9a-f-]{36})`)

// An agent never has to start or restart a session by hand: its first page
// call starts one, and a session that dies under it is replaced on the next
// call, with its tabs reopened, also when the call names the dead session.
// A session it released stays released.
func TestMCPSessionsStartThemselves(t *testing.T) {
	f := newStack(t)
	a := connectHTTP(t, f, f.key)
	page := "data:text/html,<title>Heal</title><h1>Heal me</h1>"

	out, _ := a.call("navigate", map[string]any{"url": page})
	m := startedPattern.FindStringSubmatch(out)
	if m == nil || !strings.Contains(out, "no session was open") {
		t.Fatalf("navigate with no session: %s", out)
	}
	first := m[1]

	command(t, "kill", "-s", "KILL", "openbase-session-"+first)
	deadline := time.Now().Add(time.Minute)
	for {
		var b browser
		f.json(t.Context(), "GET", "/v1/sessions/"+first, f.key, "").expect(t, 200, &b)
		if b.Status != store.Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the killed session is still RUNNING")
		}
		time.Sleep(250 * time.Millisecond)
	}

	snap, _ := a.call("snapshot", nil)
	m = startedPattern.FindStringSubmatch(snap)
	if m == nil || m[1] == first || !strings.Contains(snap, "in place of session "+first+", which ended") || !strings.Contains(snap, "reopened data:text/html") {
		t.Fatalf("snapshot after the session died: %s", snap)
	}
	if !strings.Contains(snap, "Heal me") {
		t.Fatalf("the replacement did not reopen the page: %s", snap)
	}

	// Naming the dead session reaches the session that replaced it.
	if out, _ := a.call("snapshot", map[string]any{"sessionId": first}); startedPattern.MatchString(out) || !strings.Contains(out, "Heal me") {
		t.Fatalf("snapshot naming the dead session: %s", out)
	}
	// An id the project has no session for gets a new session.
	unknown := "0b0e8a52-2c43-4a2f-9a43-7d1e2f3c4b5a"
	if out, _ := a.call("navigate", map[string]any{"url": page, "sessionId": unknown}); !strings.Contains(out, "does not exist in this project") || !startedPattern.MatchString(out) {
		t.Fatalf("navigate naming an unknown session: %s", out)
	}
	if out, _ := a.call("snapshot", map[string]any{"sessionId": unknown}); startedPattern.MatchString(out) || !strings.Contains(out, "Heal me") {
		t.Fatalf("snapshot naming the unknown session again: %s", out)
	}

	a.call("session_release", nil)
	if msg := a.fail("snapshot", nil); !strings.Contains(msg, "released") || startedPattern.MatchString(msg) {
		t.Fatalf("snapshot after session_release: %s", msg)
	}
}
