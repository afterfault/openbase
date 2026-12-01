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

var startedPattern = regexp.MustCompile(`this call started session ([0-9a-f-]{36})`)

// An agent never has to start or restart a session by hand: its first page
// call starts one, and a session that dies under it is replaced on the next
// call, with its tabs reopened. A session it released stays released.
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
	if m == nil || m[1] == first || !strings.Contains(snap, "session "+first+" ended") || !strings.Contains(snap, "in its place") || !strings.Contains(snap, "reopened data:text/html") {
		t.Fatalf("snapshot after the session died: %s", snap)
	}
	if !strings.Contains(snap, "Heal me") {
		t.Fatalf("the replacement did not reopen the page: %s", snap)
	}

	// Naming the dead session still says it ended.
	if msg := a.fail("snapshot", map[string]any{"sessionId": first}); !strings.Contains(msg, "ended") {
		t.Fatalf("snapshot of the dead session: %s", msg)
	}

	a.call("session_release", nil)
	if msg := a.fail("snapshot", nil); !strings.Contains(msg, "released") || startedPattern.MatchString(msg) {
		t.Fatalf("snapshot after session_release: %s", msg)
	}
}
