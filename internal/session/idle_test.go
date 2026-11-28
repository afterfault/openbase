// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

type pauseRecorder struct {
	mu    sync.Mutex
	state map[string]bool
	since map[string]time.Time
	calls int
}

func (p *pauseRecorder) SetPaused(id string, paused bool, since time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state[id] = paused
	if p.since != nil {
		p.since[id] = since
	}
	p.calls++
}

// Pause notifications can arrive out of order across replicas: an older one
// never overrides a newer one, and malformed ones are dropped.
func TestPauseSignalOrdering(t *testing.T) {
	rec := &pauseRecorder{state: map[string]bool{}, since: map[string]time.Time{}}
	s := &Service{pauseSeq: map[string]int64{}}
	s.gateway = pauseGateway{rec: rec}
	s.pauseSignal("a:1:200")
	s.pauseSignal("a:0:100") // stale
	if !rec.state["a"] || rec.calls != 1 {
		t.Fatalf("stale resume applied: %v %d", rec.state, rec.calls)
	}
	s.pauseSignal("a:0:300")
	if rec.state["a"] {
		t.Fatal("newer resume not applied")
	}
	for _, bad := range []string{"", "a", "a:1", "a:2:400", "a:1:x", "a:b:1:500", ":1", "a:1:400:x", "a:1:400:-5", "a:1:400:5:6"} {
		s.pauseSignal(bad)
	}
	if rec.calls != 2 {
		t.Fatalf("malformed notifications applied: %d calls, %v", rec.calls, rec.state)
	}
	// The pause carries when the owner decided it, to the gateway.
	s.pauseSignal("b:1:500:1700000000000000000")
	if got := rec.since["b"]; !got.Equal(time.Unix(0, 1700000000000000000)) || !rec.state["b"] {
		t.Fatalf("pause time not passed on: %v", got)
	}
	s.pauseSignal("b:0:600:0")
	if !rec.since["b"].IsZero() || rec.state["b"] {
		t.Fatal("resume carried a pause time")
	}
}

type pauseGateway struct {
	contract.Gateway
	rec *pauseRecorder
}

func (g pauseGateway) SetPaused(id string, paused bool, since time.Time) {
	g.rec.SetPaused(id, paused, since)
}

// freezer is a runtime whose Pause can fail after freezing the sandbox, as
// one that times out midway does.
type freezer struct {
	runtime.Runtime
	mu       sync.Mutex
	frozen   bool
	failNext bool
}

func (f *freezer) Pause(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.frozen = true
	if f.failNext {
		return context.DeadlineExceeded
	}
	return nil
}

func (f *freezer) Resume(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.frozen = false
	return nil
}

func (f *freezer) isFrozen() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.frozen
}

// A pause that fails after it froze the sandbox thaws it again, and a
// sandbox found frozen by a pause the store never recorded is thawed on
// adoption; one the store shows paused stays frozen.
func TestFailedPauseThaws(t *testing.T) {
	rt := &freezer{failNext: true}
	s := &Service{rt: rt, logger: slog.New(slog.DiscardHandler), ctx: t.Context()}
	l := &live{ctx: t.Context()}
	if s.pauseSandbox(l, "one", "c1") {
		t.Fatal("a failed pause reported success")
	}
	if rt.isFrozen() || l.paused {
		t.Fatal("a failed pause left the sandbox frozen")
	}
	rt.frozen = true
	if !s.adoptPaused(store.Session{ID: "one"}, runtime.Instance{ID: "c1", Running: true, Paused: true}) || rt.isFrozen() {
		t.Fatal("adoption kept a sandbox frozen by an unrecorded pause")
	}
	rt.frozen = true
	at := time.Now()
	if !s.adoptPaused(store.Session{ID: "one", PausedAt: &at}, runtime.Instance{ID: "c1", Running: true, Paused: true}) || !rt.isFrozen() {
		t.Fatal("adoption thawed a recorded pause")
	}
}
