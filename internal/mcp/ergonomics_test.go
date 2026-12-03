// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/store"
)

// Calls from real agent runs: navigate after the current session was
// released, and page tools on it.
func TestRestartAfterEnd(t *testing.T) {
	now := time.Now()
	released := store.Session{Status: store.Completed, ReleaseRequested: true, ExpiresAt: now.Add(time.Hour)}
	failed := store.Session{Status: store.Failed}
	for _, c := range []struct {
		name   string
		tool   string
		starts bool
		r      store.Session
		want   int
	}{
		{"navigate on the released current session", "navigate", true, released, restartFresh},
		{"navigate naming a released session", "navigate", false, released, restartNone},
		{"screenshot on the released current session", "screenshot", true, released, restartNone},
		{"scroll on the released current session", "scroll", true, released, restartNone},
		{"navigate on a failed session", "navigate", true, failed, restartInPlace},
		{"snapshot on a failed session", "snapshot", true, failed, restartInPlace},
		{"navigate while the session starts", "navigate", true, store.Session{Status: store.Pending}, restartNone},
	} {
		if got := restart(c.tool, c.starts, c.r); got != c.want {
			t.Errorf("%s: restart %d, want %d", c.name, got, c.want)
		}
	}
}

func TestNoSessionNamesNavigate(t *testing.T) {
	if !strings.Contains(noSession, "navigate") || !strings.Contains(noSession, "session_create") {
		t.Fatalf("no-session error %q names neither navigate nor session_create", noSession)
	}
}

// timeoutSeconds 45 came from real agents; it is clamped, not refused.
func TestClampWindow(t *testing.T) {
	for _, c := range []struct {
		in, want int
		note     string
	}{
		{45, 60, "timeoutSeconds 45 is below the minimum, so it is 60"},
		{60, 60, ""},
		{1800, 1800, ""},
		{21600, 21600, ""},
		{86400, 21600, "timeoutSeconds 86400 is above the maximum, so it is 21600"},
	} {
		got, note := clampWindow(c.in, "timeoutSeconds")
		if got != c.want || note != c.note {
			t.Errorf("clampWindow(%d) = %d %q, want %d %q", c.in, got, note, c.want, c.note)
		}
	}
}

func TestUnreachableExit(t *testing.T) {
	k := &call{s: &Server{}, c: &conn{}}
	other := errors.New("navigation to https://a.example/ failed: net::ERR_NAME_NOT_RESOLVED")
	if got := k.unreachable(t.Context(), store.Session{ID: "s1"}, other); !errors.Is(got, other) {
		t.Fatalf("other errors pass unchanged, got %v", got)
	}
	tunnel := errors.New("navigation to https://ohiojobs.ohio.gov/ failed: net::ERR_TUNNEL_CONNECTION_FAILED")
	got := k.unreachable(t.Context(), store.Session{ID: "s1"}, tunnel).Error()
	for _, want := range []string{"ERR_TUNNEL_CONNECTION_FAILED", "network exit", "session_create"} {
		if !strings.Contains(got, want) {
			t.Errorf("message %q lacks %q", got, want)
		}
	}
}
