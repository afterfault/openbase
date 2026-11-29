// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"sync"
	"testing"
	"time"
)

// TestAdmissionOverCapacity ramps creates to twice OPENBASE_MAX_SESSIONS
// while every admitted session stays open. The sessions under the cap start;
// every create over it answers 429 with Retry-After in under a second, and
// none waits for a browser that cannot start (503 after the start timeout).
// A released slot admits the next create.
func TestAdmissionOverCapacity(t *testing.T) {
	const capacity = 3
	t.Setenv("OPENBASE_MAX_SESSIONS", "3")
	t.Setenv("OPENBASE_CAPACITY_RETRY_AFTER", "4s")
	// Project limits above the deployment cap, so only the cap refuses.
	t.Setenv("OPENBASE_TEST_DEFAULT_CONCURRENCY", "20")
	// The admitted sessions start together; on a loaded CI host that can
	// take longer than the stack's usual 30 s. A start timeout here would be
	// the host's speed, not admission, so give them room.
	t.Setenv("OPENBASE_TEST_SESSION_START_TIMEOUT", "120s")
	f := newStack(t)

	type outcome struct {
		project string
		res     result
		took    time.Duration
	}
	var (
		mu  sync.Mutex
		all []outcome
		wg  sync.WaitGroup
	)
	// Two creates per step, one per project, a step every 300 ms, up to 2x.
	for step := range capacity {
		for _, key := range []string{f.key, f.otherKey} {
			wg.Go(func() {
				start := time.Now()
				r := f.json(t.Context(), "POST", "/v1/sessions", key, "{}")
				mu.Lock()
				all = append(all, outcome{key, r, time.Since(start)})
				mu.Unlock()
			})
		}
		if step < capacity-1 {
			time.Sleep(300 * time.Millisecond)
		}
	}
	wg.Wait()

	var admitted []browser
	refused := 0
	for _, o := range all {
		switch o.res.status {
		case 201:
			var b browser
			o.res.expect(t, 201, &b)
			if b.Status != "RUNNING" {
				t.Fatalf("admitted session %s is %s", b.ID, b.Status)
			}
			admitted = append(admitted, b)
		case 429:
			o.res.expect(t, 429, nil)
			refused++
			if o.took >= time.Second {
				t.Errorf("a create over capacity took %s to answer 429, want under 1s", o.took)
			}
			if got := o.res.header.Get("Retry-After"); got != "4" {
				t.Errorf("Retry-After %q, want 4", got)
			}
		default:
			t.Errorf("create answered HTTP %d after %s (%s), want 201 or a fast 429", o.res.status, o.took, o.res.data)
		}
	}
	if len(admitted) != capacity || refused != capacity {
		t.Fatalf("%d admitted and %d refused of %d creates, want %d and %d", len(admitted), refused, len(all), capacity, capacity)
	}
	t.Logf("ramp to 2x capacity: %d admitted, %d refused (429), 0 start timeouts", len(admitted), refused)

	// The cap counts live sessions: releasing one admits the next create.
	f.release(t, f.keyFor(admitted[0]), admitted[0].ID)
	next := f.create(t, f.key, "{}")
	r := f.json(t.Context(), "POST", "/v1/sessions", f.otherKey, "{}")
	r.expect(t, 429, nil)
	if r.header.Get("Retry-After") == "" {
		t.Error("no Retry-After on a refusal after the release")
	}
	for _, b := range append(admitted[1:], next) {
		f.release(t, f.keyFor(b), b.ID)
	}
}
