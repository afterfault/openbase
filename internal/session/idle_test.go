// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"sync"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

type pauseRecorder struct {
	mu    sync.Mutex
	state map[string]bool
	calls int
}

func (p *pauseRecorder) SetPaused(id string, paused bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state[id] = paused
	p.calls++
}

// Pause notifications can arrive out of order across replicas: an older one
// never overrides a newer one, and malformed ones are dropped.
func TestPauseSignalOrdering(t *testing.T) {
	rec := &pauseRecorder{state: map[string]bool{}}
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
	for _, bad := range []string{"", "a", "a:1", "a:2:400", "a:1:x", "a:b:1:500", ":1", "a:1:400:5"} {
		s.pauseSignal(bad)
	}
	if rec.calls != 2 {
		t.Fatalf("malformed notifications applied: %d calls, %v", rec.calls, rec.state)
	}
}

type pauseGateway struct {
	contract.Gateway
	rec *pauseRecorder
}

func (g pauseGateway) SetPaused(id string, paused bool) { g.rec.SetPaused(id, paused) }
