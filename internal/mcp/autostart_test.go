// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/store"
)

func TestCreateRetryingWaitsForCapacity(t *testing.T) {
	prevWait, prevPoll := capacityWait, capacityPoll
	t.Cleanup(func() { capacityWait, capacityPoll = prevWait, prevPoll })
	capacityWait, capacityPoll = 2*time.Second, 10*time.Millisecond
	full := &store.Busy{Err: store.ErrDeploymentCapacity, Limit: 7}

	n := 0
	r, err := createRetrying(t.Context(), func() (store.Session, error) {
		n++
		if n < 3 {
			return store.Session{}, full
		}
		return store.Session{ID: "s"}, nil
	})
	if err != nil || r.ID != "s" || n != 3 {
		t.Fatalf("a slot that frees: %v %q after %d creates", err, r.ID, n)
	}

	capacityWait = 50 * time.Millisecond
	n = 0
	start := time.Now()
	_, err = createRetrying(t.Context(), func() (store.Session, error) { n++; return store.Session{}, full })
	var busy *store.Busy
	if !errors.As(err, &busy) || n < 2 {
		t.Fatalf("still full: %v after %d creates", err, n)
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("waited %s, past the capacity wait", took)
	}
}

func TestReplaceable(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name string
		r    store.Session
		want bool
	}{
		{"failed", store.Session{Status: store.Failed, FailureReason: "out_of_memory"}, true},
		{"timed out", store.Session{Status: store.TimedOut}, true},
		{"ran out its time", store.Session{Status: store.Completed, CreatedAt: now.Add(-time.Hour), ExpiresAt: now.Add(-time.Minute)}, true},
		{"released", store.Session{Status: store.Completed, ReleaseRequested: true, ExpiresAt: now.Add(time.Hour)}, false},
		{"running", store.Session{Status: store.Running}, false},
		{"starting", store.Session{Status: store.Pending}, false},
	} {
		if got := replaceable(c.r); got != c.want {
			t.Errorf("%s: replaceable %t, want %t", c.name, got, c.want)
		}
	}
	for tool, want := range map[string]bool{"snapshot": true, "navigate": true, "session_extend": false, "recording": false, "decide_action": false} {
		if got := startsSession(tool, drives(tool, nil)); got != want {
			t.Errorf("%s starts a session: %t, want %t", tool, got, want)
		}
	}
	if !drives("drag", nil) {
		t.Error("drag drives the page: it must be refused while a person holds control")
	}
}

// replacement follows the whole chain, however long, and shortens it; a
// loop ends.
func TestReplacementChain(t *testing.T) {
	k := &call{c: &conn{}}
	for i := 0; i < 20; i++ {
		k.replaced(fmt.Sprintf("s%d", i), fmt.Sprintf("s%d", i+1))
	}
	if got := k.replacement("s0"); got != "s20" {
		t.Fatalf("replacement(s0) = %s, want s20", got)
	}
	if got := k.c.replaced["s0"]; got != "s20" {
		t.Errorf("the chain was not shortened: s0 -> %s", got)
	}
	k.replaced("a", "b")
	k.replaced("b", "a")
	if got := k.replacement("a"); got != "b" && got != "a" {
		t.Errorf("replacement in a loop = %s", got)
	}
}
