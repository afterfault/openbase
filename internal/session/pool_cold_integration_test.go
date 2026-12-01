// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package session

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store/storetest"
)

// blockingPooler counts pooled starts and holds each until release closes.
type blockingPooler struct {
	fakeSandboxes
	warm    atomic.Int32
	release chan struct{}
}

func (c *blockingPooler) StartWarm(ctx context.Context, _ runtime.WarmLaunch) (runtime.Instance, error) {
	c.warm.Add(1)
	select {
	case <-c.release:
	case <-ctx.Done():
	}
	return runtime.Instance{}, errors.New("no sandbox in this test")
}

func (c *blockingPooler) Claim(context.Context, string, string) (runtime.Instance, error) {
	return runtime.Instance{}, errors.New("no sandbox in this test")
}

// While creates the pool could not serve are cold-starting, the pool still
// refills up to its size, so steady churn cannot keep it empty; it grows past
// its size, toward the demand of a burst, once the cold starts end.
func TestRefillRunsAlongsideColdStarts(t *testing.T) {
	db, _ := storetest.Postgres(t)
	rt := &blockingPooler{release: make(chan struct{})}
	cfg := config.Config{StartTimeout: 5 * time.Second}
	cfg.Warm = config.Pools{Parallel: 8, Pools: []config.WarmPool{{Name: "default", Size: 2, Min: 2, Max: 4, Ratio: 0.25, MaxAge: time.Hour}}}
	svc := New(t.Context(), cfg, db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	if !svc.pools.enabled() {
		t.Fatal("the pool is not enabled")
	}
	var starts sync.WaitGroup
	defer starts.Wait()
	defer close(rt.release)
	reconcile := func() {
		if err := svc.pools.reconcile(t.Context(), t.Context(), &starts); err != nil {
			t.Fatal(err)
		}
	}
	// A burst of six missed the empty pool: demand is six, capped at four.
	for range 6 {
		if err := db.WarmMiss(t.Context(), "default"); err != nil {
			t.Fatal(err)
		}
	}
	waitStarts := func(want int32) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for rt.warm.Load() < want && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond) // and no more than that
		if n := rt.warm.Load(); n != want {
			t.Fatalf("the pool has started %d sandbox(es), want %d", n, want)
		}
	}
	done := svc.pools.coldStart()
	reconcile()
	waitStarts(2) // up to its size alongside the cold start
	reconcile()
	waitStarts(2) // not past it while the cold start runs
	done()
	select {
	case <-svc.pools.wake:
	default:
		t.Fatal("the end of the last cold start did not wake the pool manager")
	}
	reconcile()
	waitStarts(4) // then toward the burst's demand, up to its max
}
