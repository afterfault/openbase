// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package session

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

// timedStarts records when each session's sandbox start began.
type timedStarts struct {
	*slowStarts
	mu sync.Mutex
	at map[string]time.Time
}

func (f *timedStarts) Start(ctx context.Context, l runtime.Launch) (runtime.Instance, error) {
	f.mu.Lock()
	f.at[l.SessionID] = time.Now()
	f.mu.Unlock()
	return f.slowStarts.Start(ctx, l)
}

// A fork admitted for the warm pool whose browser went to another session
// waits for its start slot as long as its call waits, not only startWait.
func TestForkStartSlotWaitsAsLongAsItsCall(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, err := db.CreateProject(t.Context(), "fork-slot", 10)
	if err != nil {
		t.Fatal(err)
	}
	rt := newWarmHost(t, 0)
	svc := New(t.Context(), admissionConfig(1, defaultPool), db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noGateway{}
	spec := svc.pools.spec["default"]
	addReady(t, db, rt, "default", spec)
	params := store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, MaxStarting: 1}
	holder, _, err := db.Admit(t.Context(), params)
	if err != nil {
		t.Fatal(err)
	}
	params.WarmFirst, params.WarmPool, params.WarmSpec = true, "default", spec
	fork, _, err := db.Admit(t.Context(), params)
	if err != nil {
		t.Fatal(err)
	}
	svc.forkq.until.Store(fork.ID, time.Now().Add(startWait+10*time.Second))
	began := time.Now()
	waited := make(chan error, 1)
	go func() { waited <- svc.startSlot(t.Context(), fork) }()
	select {
	case err := <-waited:
		t.Fatalf("the fork stopped waiting after %s, before its call did: %v", time.Since(began), err)
	case <-time.After(startWait + time.Second):
	}
	if _, err := db.Finish(t.Context(), holder.ID, store.Failed, contract.FailureBrowserStart, "test"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-waited:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the fork did not get the freed slot")
	}

	// Without a waiting call, the same session gives up after startWait.
	other, _, err := db.Admit(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, MaxStarting: 1, WarmFirst: true, WarmPool: "default", WarmSpec: spec})
	if err != nil {
		t.Fatal(err)
	}
	began = time.Now()
	if err := svc.startSlot(t.Context(), other); !errors.As(err, &capacityEnd{}) {
		t.Fatalf("a create with no waiting call: %v after %s, want the capacity ending", err, time.Since(began))
	}
}

// A real start that reaches ready (the lifecycle, Postgres admission)
// wakes a fork waiting for its start slot at once, not at the next poll.
func TestStartReadyWakesAWaitingFork(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, err := db.CreateProject(t.Context(), "fork-wake", 10)
	if err != nil {
		t.Fatal(err)
	}
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }))
	defer agent.Close()
	prev := forkPoll
	forkPoll = 20 * time.Second // only a wake-up can be in time
	t.Cleanup(func() { forkPoll = prev })
	rt := &timedStarts{slowStarts: &slowStarts{delay: 1500 * time.Millisecond, healthy: agent.URL, sandboxes: map[string]runtime.Instance{}}, at: map[string]time.Time{}}
	cfg := config.Config{StartTimeout: 10 * time.Second, MaxStarting: 1, CapacityRetryAfter: time.Second, Starts: config.Starts{Attempts: 1}, Replica: config.Replica{ID: "r1"}}
	svc := New(t.Context(), cfg, db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noGateway{}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	params := store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, KeepAlive: true}

	// A create holds the only start slot for 1.5 s.
	ready := make(chan time.Time, 1)
	go func() {
		if _, err := svc.Create(ctx, params); err != nil {
			t.Error(err)
		}
		ready <- time.Now()
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		rt.mu.Lock()
		n := len(rt.at)
		rt.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first create did not start")
		}
	}
	forks, err := svc.startForks(ctx, project, "src", 1, params, testSeed(), ForkOptions{Wait: 20 * time.Second})
	if err != nil || len(forks) != 1 {
		t.Fatalf("%d forks: %v", len(forks), err)
	}
	first := <-ready
	rt.mu.Lock()
	began := rt.at[forks[0].Session.ID]
	rt.mu.Unlock()
	if gap := began.Sub(first); began.IsZero() || gap > 500*time.Millisecond {
		t.Fatalf("the fork started %s after the start it waited for was ready", gap)
	}
}
