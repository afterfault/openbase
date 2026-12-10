// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

// startCap is a fake admission with OPENBASE_MAX_STARTING = limit: a create
// is refused for start capacity while limit (less its StartReserve) are
// starting; an admitted one starts for took, then frees its slot as the
// lifecycle does.
type startCap struct {
	s                *Service
	limit            int
	took             time.Duration
	mu               sync.Mutex
	starting, most   int
	calls, refusals  atomic.Int32
	reserved         atomic.Int32
	cancelledCreates atomic.Int32
}

func (c *startCap) create(ctx context.Context, p store.CreateParams) (store.Session, error) {
	c.calls.Add(1)
	if p.StartReserve > 0 {
		c.reserved.Add(1)
	}
	c.mu.Lock()
	if c.starting >= c.limit-p.StartReserve {
		c.mu.Unlock()
		c.refusals.Add(1)
		return store.Session{}, &store.Busy{Err: store.ErrStartCapacity, RetryAfter: 5 * time.Second, Limit: c.limit}
	}
	c.starting++
	c.most = max(c.most, c.starting)
	c.mu.Unlock()
	time.Sleep(c.took)
	if ctx.Err() != nil {
		c.cancelledCreates.Add(1)
	}
	c.mu.Lock()
	c.starting--
	c.mu.Unlock()
	c.s.startEnded()
	return store.Session{ID: p.ID, Status: store.Running}, nil
}

func newStartCap(limit int, took time.Duration) *startCap {
	s := &Service{}
	s.cfg.CapacityRetryAfter = 5 * time.Second
	c := &startCap{s: s, limit: limit, took: took}
	s.fork.create = c.create
	return c
}

// A fork of 20 under a start cap of 3 starts all 20 in one call, three at a
// time, in about the time 20 starts take at three at once.
func TestForksWaitForStartSlots(t *testing.T) {
	c := newStartCap(3, 60*time.Millisecond)
	var started atomic.Int32
	began := time.Now()
	forks, err := c.s.startForks(context.Background(), "p1", "src", 20, store.CreateParams{ProjectID: "p1"}, contract.Seed{},
		ForkOptions{Wait: 30 * time.Second, Started: func(Fork) { started.Add(1) }})
	took := time.Since(began)
	if err != nil || len(forks) != 20 || started.Load() != 20 {
		t.Fatalf("started %d (callback %d): %v", len(forks), started.Load(), err)
	}
	if c.most > 3 {
		t.Fatalf("%d started at once under a cap of 3", c.most)
	}
	// 7 rounds of 60 ms; waiting forks wake when a start ends, not on the
	// one-second poll.
	if took > 7*60*time.Millisecond+600*time.Millisecond {
		t.Fatalf("20 forks under a cap of 3 took %s", took)
	}
	ids := map[string]bool{}
	for _, f := range forks {
		ids[f.Session.ID] = true
	}
	if len(ids) != 20 {
		t.Fatalf("%d distinct forks", len(ids))
	}
}

// A refusal for anything but start capacity (the deployment's or the
// project's live sessions) fails the fork at once, as before.
func TestForkFailsAtOnceOnLiveLimits(t *testing.T) {
	for _, refusal := range []error{
		&store.Busy{Err: store.ErrDeploymentCapacity, Limit: 4},
		&store.Busy{Err: store.ErrCapacity, Limit: 4},
		errors.New("browser did not start"),
	} {
		s := &Service{}
		var calls atomic.Int32
		s.fork.create = func(context.Context, store.CreateParams) (store.Session, error) {
			calls.Add(1)
			return store.Session{}, refusal
		}
		began := time.Now()
		forks, err := s.startForks(context.Background(), "p1", "src", 5, store.CreateParams{}, contract.Seed{}, ForkOptions{Wait: time.Minute})
		if len(forks) != 0 || !errors.Is(err, refusal) || calls.Load() != 5 || time.Since(began) > time.Second {
			t.Fatalf("%v: %d forks, %d creates in %s: %v", refusal, len(forks), calls.Load(), time.Since(began), err)
		}
	}
}

// A fork still refused when the wait is over fails with the start-capacity
// refusal; with no wait it is not tried again.
func TestForkWaitEnds(t *testing.T) {
	c := newStartCap(0, 0) // every create is refused
	began := time.Now()
	forks, err := c.s.startForks(context.Background(), "p1", "src", 2, store.CreateParams{}, contract.Seed{}, ForkOptions{Wait: 1500 * time.Millisecond})
	took := time.Since(began)
	if len(forks) != 0 || !errors.Is(err, store.ErrStartCapacity) || took < 1400*time.Millisecond || took > 3*time.Second {
		t.Fatalf("%d forks after %s: %v", len(forks), took, err)
	}
	c = newStartCap(0, 0)
	if _, err := c.s.startForks(context.Background(), "p1", "src", 3, store.CreateParams{}, contract.Seed{}, ForkOptions{}); !errors.Is(err, store.ErrStartCapacity) || c.calls.Load() != 3 {
		t.Fatalf("no wait: %d creates: %v", c.calls.Load(), err)
	}
}

// A caller that goes away stops the waiting forks, while forks already
// admitted start to the end with their seed.
func TestForkCallerGoneStopsWaiting(t *testing.T) {
	c := newStartCap(2, 400*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	began := time.Now()
	forks, err := c.s.startForks(ctx, "p1", "src", 6, store.CreateParams{}, contract.Seed{}, ForkOptions{Wait: time.Minute})
	if len(forks) != 2 || !errors.Is(err, store.ErrStartCapacity) {
		t.Fatalf("after the caller left: %d forks: %v", len(forks), err)
	}
	if c.cancelledCreates.Load() != 0 {
		t.Fatal("an admitted fork's create saw the caller's cancellation")
	}
	if took := time.Since(began); took > time.Second {
		t.Fatalf("waiting forks held on for %s after the caller left", took)
	}
	n := 0
	c.s.fork.seeds.Range(func(any, any) bool { n++; return true })
	if n != 0 {
		t.Fatalf("%d seeds left behind", n)
	}
}

// A create that is not a fork, refused for start capacity, makes waiting
// forks leave it one slot until it is admitted.
func TestWaitingForksLeaveASlotToRefusedCreates(t *testing.T) {
	s := &Service{}
	s.cfg.CapacityRetryAfter = 5 * time.Second
	if s.startReserve() != 0 {
		t.Fatal("reserve with nobody refused")
	}
	// A fork's own refusal does not count.
	s.fork.seeds.Store("fork-1", contract.Seed{})
	s.noteStart(store.CreateParams{ID: "fork-1"}, &store.Busy{Err: store.ErrStartCapacity})
	if s.startReserve() != 0 {
		t.Fatal("a fork's refusal reserved a slot")
	}
	s.noteStart(store.CreateParams{}, &store.Busy{Err: store.ErrDeploymentCapacity})
	if s.startReserve() != 0 {
		t.Fatal("a live-limit refusal reserved a start slot")
	}
	s.noteStart(store.CreateParams{}, &store.Busy{Err: store.ErrStartCapacity})
	if s.startReserve() != 1 {
		t.Fatal("no slot left to a refused create")
	}
	s.noteStart(store.CreateParams{}, nil)
	if s.startReserve() != 0 {
		t.Fatal("reserve kept after the create was admitted")
	}
	// The reserve lapses on its own.
	s.forkq.demand.Store(time.Now().Add(-time.Minute).UnixNano())
	if s.startReserve() != 0 {
		t.Fatal("old refusal still reserves a slot")
	}

	// Forks waiting under a cap of 3 then start two at a time.
	c := newStartCap(3, 40*time.Millisecond)
	c.s.noteStart(store.CreateParams{}, &store.Busy{Err: store.ErrStartCapacity})
	forks, err := c.s.startForks(context.Background(), "p1", "src", 6, store.CreateParams{}, contract.Seed{}, ForkOptions{Wait: 10 * time.Second})
	if err != nil || len(forks) != 6 || c.most > 2 || c.reserved.Load() == 0 {
		t.Fatalf("with a refused create waiting: %d forks, %d at once: %v", len(forks), c.most, err)
	}
}

// Each fork reports what its agent carried.
func TestForkCarriedReport(t *testing.T) {
	s := &Service{}
	s.fork.create = func(_ context.Context, p store.CreateParams) (store.Session, error) {
		s.forkq.carried.Store(p.ID, &contract.Carried{Cookies: 2, IndexedDB: &contract.CarriedIDB{Databases: 1, Records: 3}})
		return store.Session{ID: p.ID, Status: store.Running}, nil
	}
	var mu sync.Mutex
	var seen []Fork
	forks, err := s.startForks(context.Background(), "p1", "src", 3, store.CreateParams{}, contract.Seed{}, ForkOptions{Started: func(f Fork) {
		mu.Lock()
		seen = append(seen, f)
		mu.Unlock()
	}})
	if err != nil || len(forks) != 3 || len(seen) != 3 {
		t.Fatalf("%d forks, %d reported: %v", len(forks), len(seen), err)
	}
	for _, f := range forks {
		if f.Carried == nil || f.Carried.Cookies != 2 || f.Carried.IndexedDB.Records != 3 {
			t.Fatalf("fork %s carried %+v", f.Session.ID, f.Carried)
		}
	}
	n := 0
	s.forkq.carried.Range(func(any, any) bool { n++; return true })
	if n != 0 {
		t.Fatalf("%d reports left behind", n)
	}
}

// plantSeed reads the agent's report, takes the time the agent needs (the
// client's 2 s timeout does not apply) and accepts an agent that reports
// nothing.
func TestPlantSeedReadsTheReport(t *testing.T) {
	var answer string
	var delay time.Duration
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != contract.AgentPathSeed || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", 400)
			return
		}
		time.Sleep(delay)
		_, _ = w.Write([]byte(answer))
	}))
	defer agent.Close()
	s := &Service{}
	i, l := runtime.Instance{AgentURL: agent.URL}, runtime.Launch{Token: "tok"}
	answer, delay = `{"cookies":1,"tabs":1,"localStorage":0,"sessionStorage":0,"forms":{"fields":2},"skipped":[{"item":"forms","tab":0,"reason":"missing","count":1}]}`, 2500*time.Millisecond
	c, err := s.plantSeed(context.Background(), i, l, contract.Seed{})
	if err != nil || c == nil || c.Forms == nil || c.Forms.Fields != 2 || len(c.Skipped) != 1 {
		t.Fatalf("report %+v: %v", c, err)
	}
	answer, delay = "", 0
	if c, err := s.plantSeed(context.Background(), i, l, contract.Seed{}); err != nil || c != nil {
		t.Fatalf("an agent that reports nothing: %+v, %v", c, err)
	}
}
