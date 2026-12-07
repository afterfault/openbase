// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package compile

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

// TestWaitAnswersOnceTheSessionIsReleased: a run's status turns final
// before its session is released. Wait must not answer in between, or a
// caller that starts the next run at once finds the project's concurrency
// still taken by this one. A paused run answers at once: its session stays.
func TestWaitAnswersOnceTheSessionIsReleased(t *testing.T) {
	db, _ := storetest.Postgres(t)
	ctx := t.Context()
	key, _ := auth.NewAPIKey()
	if err := db.Bootstrap(ctx, auth.Digest(key), 50); err != nil {
		t.Fatal(err)
	}
	p, err := db.Authenticate(ctx, auth.Digest(key))
	if err != nil {
		t.Fatal(err)
	}
	fn, err := db.CreateCompiled(ctx, store.CompiledFunction{ProjectID: p.ID, Name: "f", Origin: "https://example.test"}, json.RawMessage("{}"), "h")
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{DB: db}
	start := func() (store.CompiledRun, chan struct{}) {
		run, err := db.StartCompiledRun(ctx, p.ID, fn.ID, 1, "")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		s.mu.Lock()
		if s.running == nil {
			s.running = map[string]chan struct{}{}
		}
		s.running[run.ID] = done
		s.mu.Unlock()
		return run, done
	}
	wait := func(id string) <-chan store.CompiledRun {
		out := make(chan store.CompiledRun, 1)
		go func() {
			r, err := s.Wait(ctx, p, id, 10*time.Second)
			if err != nil {
				t.Error(err)
			}
			out <- r
		}()
		return out
	}

	// Ended, session not yet released: Wait holds on.
	run, done := start()
	if err := db.FinishCompiledRun(ctx, p.ID, run.ID, store.CompiledSucceeded, json.RawMessage("{}"), "", 0, 0, json.RawMessage("[]")); err != nil {
		t.Fatal(err)
	}
	got := wait(run.ID)
	select {
	case r := <-got:
		t.Fatalf("Wait answered %s before the run released its session", r.Status)
	case <-time.After(700 * time.Millisecond):
	}
	close(done)
	select {
	case r := <-got:
		if r.Status != store.CompiledSucceeded {
			t.Fatalf("status %s", r.Status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Wait did not answer once the session was released")
	}

	// Paused: the run keeps its session while it waits for a repair.
	run, done = start()
	defer close(done)
	if err := db.PauseCompiledRun(ctx, p.ID, run.ID, "s1", json.RawMessage("{}")); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-wait(run.ID):
		if r.Status != store.CompiledPaused {
			t.Fatalf("status %s", r.Status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Wait held on a paused run")
	}
}
