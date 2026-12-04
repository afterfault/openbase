// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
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
	idle := store.Session{Status: store.Completed, ExpiresAt: now.Add(-time.Minute)}
	for _, c := range []struct {
		name                string
		tool                string
		starts, named, ours bool
		r                   store.Session
		want                int
	}{
		{"navigate on the released current session", "navigate", true, false, true, released, restartFresh},
		{"screenshot on the released current session", "screenshot", true, false, true, released, restartNone},
		{"scroll on the released current session", "scroll", true, false, true, released, restartNone},
		{"navigate on a failed session", "navigate", true, false, true, failed, restartInPlace},
		{"snapshot on a failed session", "snapshot", true, false, true, failed, restartInPlace},
		{"navigate while the session starts", "navigate", true, false, true, store.Session{Status: store.Pending}, restartNone},
		{"navigate naming its released session", "navigate", true, true, true, released, restartFresh},
		{"snapshot naming its released session", "snapshot", true, true, true, released, restartFresh},
		{"click naming its timed-out session", "click", true, true, true, idle, restartInPlace},
		{"click naming another client's failed session", "click", true, true, false, failed, restartFresh},
		{"session_info naming an ended session", "session_info", false, true, true, failed, restartNone},
		{"navigate naming a session that is starting", "navigate", true, true, true, store.Session{Status: store.Pending}, restartNone},
	} {
		if got := restart(c.tool, c.starts, c.named, c.ours, c.r); got != c.want {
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

type fakeLinks map[string]bool

func (f fakeLinks) Connected(id string) bool { return f[id] }

// The error of a navigate the home exit did not carry says the exit's
// state in its metadata: offline only when the exit is not connected.
func TestUnreachableExitState(t *testing.T) {
	tunnel := errors.New("navigation to http://192.168.1.1/ failed: net::ERR_TUNNEL_CONNECTION_FAILED")
	for _, c := range []struct {
		name   string
		paused bool
		links  ExitLinks
		want   string
	}{
		{"offline", false, fakeLinks{}, exitOffline},
		{"connected", false, fakeLinks{"x1": true}, exitConnected},
		{"paused", true, fakeLinks{}, exitPaused},
		{"unknown", false, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &Server{d: Deps{Exits: c.links},
				sessionExit: func(context.Context, string) (string, error) { return "home", nil },
				exitByName: func(context.Context, string, string) (store.Exit, error) {
					return store.Exit{ID: "x1", Name: "home", Paused: c.paused}, nil
				}}
			k := &call{s: s, c: &conn{}}
			err := k.unreachable(t.Context(), store.Session{ID: "s1"}, tunnel)
			if !strings.Contains(err.Error(), tunnel.Error()) {
				t.Fatalf("the navigation error is lost: %v", err)
			}
			m := exitMeta(err)
			got := ""
			if v, ok := m[exitStateMeta].(map[string]any); ok {
				got, _ = v["state"].(string)
				if v["name"] != "home" {
					t.Errorf("exit name = %v", v["name"])
				}
			}
			if got != c.want {
				t.Errorf("state = %q, want %q (%v)", got, c.want, err)
			}
		})
	}
	if m := exitMeta(errors.New("net::ERR_NAME_NOT_RESOLVED")); m != nil {
		t.Errorf("metadata for another error: %v", m)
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
