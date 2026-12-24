// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"regexp"
	"strconv"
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

// TestAdmissionBurstOverWarmPool fans out ten creates at once against a warm
// pool of three, with the admission caps the host derives by default. Every
// create answers at once: it is admitted and runs, or it is refused with 429
// saying how many sessions are starting and how long to wait, never a start
// timeout. Retrying the refused ones after Retry-After runs all ten.
//
// Each admitted session is released once it is seen running. The session
// cap the host derives is below ten on a small host: two sessions per CPU
// at the default two CPUs each (HostCapacity) is 8 on a 4-CPU GitHub-hosted
// runner, and sessions held to the end left the last two creates refused for
// good with "all 8 sessions in use".
//
// "At once" is the server's own time, from its Server-Timing: the creates
// of one project take their turns at admission, and a refusal must not wait
// for the turns of those queued ahead of it. The time the test's client
// sees adds the host's scheduling of a burst under the race detector, which
// on a loaded CI runner alone can reach a second.
func TestAdmissionBurstOverWarmPool(t *testing.T) {
	const burst = 10
	t.Setenv("OPENBASE_MAX_SESSIONS", "auto")
	t.Setenv("OPENBASE_MAX_STARTING", "auto")
	t.Setenv("OPENBASE_CAPACITY_RETRY_AFTER", "2s")
	t.Setenv("OPENBASE_WARM_POOL_SIZE", "3")
	t.Setenv("OPENBASE_TEST_DEFAULT_CONCURRENCY", "20")
	t.Setenv("OPENBASE_TEST_SESSION_START_TIMEOUT", "120s")
	f := newStack(t)
	waitFor(t, "three ready pooled browsers", 3*time.Minute, func() bool {
		warms, err := f.db.Warms(t.Context())
		ready := 0
		for _, w := range warms {
			if w.State == "ready" {
				ready++
			}
		}
		return err == nil && ready >= 3
	})

	starting := regexp.MustCompile(`capacity: (\d+) starting, retry in (\d+) s`)
	pending := burst
	deadline := time.Now().Add(4 * time.Minute)
	for round := 0; pending > 0; round++ {
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d creates still refused after %d rounds", pending, burst, round)
		}
		var (
			mu   sync.Mutex
			res  []result
			took []time.Duration
			wg   sync.WaitGroup
		)
		for range pending {
			wg.Go(func() {
				start := time.Now()
				r := f.json(t.Context(), "POST", "/v1/sessions", f.key, "{}")
				mu.Lock()
				res, took = append(res, r), append(took, time.Since(start))
				mu.Unlock()
			})
		}
		wg.Wait()
		refused := 0
		for i, r := range res {
			switch r.status {
			case 201:
				var b browser
				r.expect(t, 201, &b)
				if b.Status != "RUNNING" {
					t.Fatalf("admitted session %s is %s", b.ID, b.Status)
				}
				f.release(t, f.key, b.ID)
			case 429:
				if refused++; refused == 1 {
					t.Logf("refused: %s", r.data)
				}
				d := serverTime(t, r)
				t.Logf("refused in %s at the server, %s at the client", d.Round(time.Millisecond), took[i].Round(time.Millisecond))
				if d >= time.Second {
					t.Errorf("a refused create took the server %s to answer (%s at the client), want under 1s", d, took[i])
				}
				// The memory guard may refuse first on a small host: it counts
				// the burst's sessions still starting at the working set.
				if m := starting.FindSubmatch(r.data); m == nil && !bytes.Contains(r.data, []byte("sessions in use, retry in")) && !bytes.Contains(r.data, []byte("low on memory, retry in")) {
					t.Errorf("refusal %s does not say what is full and when to retry", r.data)
				}
				if r.header.Get("Retry-After") != "2" {
					t.Errorf("Retry-After %q, want 2", r.header.Get("Retry-After"))
				}
			default:
				t.Fatalf("create answered HTTP %d after %s (%s), want 201 or a fast 429", r.status, took[i], r.data)
			}
		}
		t.Logf("round %d: %d creates, %d running, %d refused", round, pending, pending-refused, refused)
		if round == 0 && refused == burst {
			t.Fatal("the burst admitted nothing")
		}
		pending = refused
		if pending > 0 {
			time.Sleep(2 * time.Second)
		}
	}
}

var serverTimingApp = regexp.MustCompile(`(?:^|,)\s*app;dur=([0-9.]+)`)

// serverTime is the time the server says it spent on a request
// (Server-Timing app;dur).
func serverTime(t *testing.T, r result) time.Duration {
	t.Helper()
	header := r.header.Get("Server-Timing")
	m := serverTimingApp.FindStringSubmatch(header)
	if m == nil {
		t.Fatalf("no Server-Timing app;dur in %q", header)
	}
	ms, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		t.Fatal(err)
	}
	return time.Duration(ms * float64(time.Millisecond))
}
