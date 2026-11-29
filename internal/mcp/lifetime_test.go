// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

func TestEndedSessionMessage(t *testing.T) {
	created := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	ended := created.Add(45 * time.Minute)
	s := &Server{urls: map[string]string{"s1": "https://shop.example/cart", "s2": "https://a.example/", "s3": "https://a.example/", "s4": "https://a.example/"}}
	cases := []struct {
		name string
		r    store.Session
		want []string
	}{
		{"idle timeout", store.Session{ID: "s1", Status: store.TimedOut, KeepAlive: true, CreatedAt: created, ExpiresAt: ended, EndedAt: &ended, ActivityTimeoutSec: 1800, ContextID: "c1"},
			[]string{"session s1 ended at 2026-11-28T10:45:00Z (idle timeout 1800 s)", "last URL https://shop.example/cart", "create a new one with session_create (contextId c1 keeps its logins)"}},
		{"fixed timeout", store.Session{ID: "s2", Status: store.TimedOut, CreatedAt: created, ExpiresAt: created.Add(300 * time.Second), EndedAt: &ended},
			[]string{"session s2 ended at 2026-11-28T10:45:00Z (timeout 300 s)", "create a new one with session_create"}},
		{"released", store.Session{ID: "s3", Status: store.Completed, ReleaseRequested: true, CreatedAt: created, ExpiresAt: ended.Add(time.Hour), EndedAt: &ended},
			[]string{"(released)"}},
		{"failed", store.Session{ID: "s4", Status: store.Failed, FailureDetail: "browser crashed", CreatedAt: created, ExpiresAt: ended.Add(time.Hour), EndedAt: &ended},
			[]string{"(failed: browser crashed)"}},
		{"starting", store.Session{ID: "s5", Status: store.Pending},
			[]string{"session s5 is still starting"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			msg := describe((&call{s: s, c: &conn{}}).ended(context.Background(), c.r))
			for _, w := range c.want {
				if !strings.Contains(msg, w) {
					t.Errorf("%q\nlacks %q", msg, w)
				}
			}
			if strings.Contains(msg, "no current session") || !strings.Contains(msg, "it is "+c.r.Status+", not RUNNING") && c.r.Status != store.Pending {
				t.Errorf("vague message: %s", msg)
			}
			if c.name == "fixed timeout" && strings.Contains(msg, "contextId") {
				t.Errorf("context named without one: %s", msg)
			}
		})
	}
}

func TestEndedCallNamesSession(t *testing.T) {
	// A call whose session was not looked up keeps its own error.
	s := &Server{}
	k := &call{s: s, c: &conn{}}
	if err := s.endedCall(context.Background(), k, contract.ErrNotRunning); !errors.Is(err, contract.ErrNotRunning) {
		t.Fatalf("no session to name, got %v", err)
	}
}

func TestHoldExtendsUntilStopped(t *testing.T) {
	var mu sync.Mutex
	n := 0
	stop := holdEvery(t.Context(), 10*time.Millisecond, func(context.Context) {
		mu.Lock()
		n++
		mu.Unlock()
	})
	time.Sleep(75 * time.Millisecond)
	stop()
	mu.Lock()
	got := n
	mu.Unlock()
	if got < 3 {
		t.Fatalf("extended %d times in 75 ms at a 10 ms interval", got)
	}
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if n != got {
		t.Fatalf("extended after stop: %d then %d", got, n)
	}
	for window, want := range map[int]time.Duration{60: 20 * time.Second, 1800: 30 * time.Second} {
		if got := holdInterval(window); got != want {
			t.Errorf("interval for a %d s window: %v, want %v", window, got, want)
		}
	}
}
