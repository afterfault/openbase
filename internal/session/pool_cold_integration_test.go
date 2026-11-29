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

// countingPooler counts pooled starts; each fails at once, which is enough
// for the manager to have tried.
type countingPooler struct {
	fakeSandboxes
	warm atomic.Int32
}

func (c *countingPooler) StartWarm(context.Context, runtime.WarmLaunch) (runtime.Instance, error) {
	c.warm.Add(1)
	return runtime.Instance{}, errors.New("no sandbox in this test")
}

func (c *countingPooler) Claim(context.Context, string, string) (runtime.Instance, error) {
	return runtime.Instance{}, errors.New("no sandbox in this test")
}

// A refill waits while a create the pool could not serve is cold-starting,
// and goes ahead once that start ends.
func TestRefillWaitsForColdStarts(t *testing.T) {
	db, _ := storetest.Postgres(t)
	rt := &countingPooler{}
	cfg := config.Config{StartTimeout: 5 * time.Second}
	cfg.Warm = config.Pools{Parallel: 2, Pools: []config.WarmPool{{Name: "default", Size: 2, Min: 2, Max: 2, MaxAge: time.Hour}}}
	svc := New(t.Context(), cfg, db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	if !svc.pools.enabled() {
		t.Fatal("the pool is not enabled")
	}
	reconcile := func() {
		var starts sync.WaitGroup
		if err := svc.pools.reconcile(t.Context(), t.Context(), &starts); err != nil {
			t.Fatal(err)
		}
		starts.Wait()
	}
	done := svc.pools.coldStart()
	reconcile()
	if n := rt.warm.Load(); n != 0 {
		t.Fatalf("the pool refilled %d sandbox(es) during a cold start", n)
	}
	done()
	select {
	case <-svc.pools.wake:
	default:
		t.Fatal("the end of the last cold start did not wake the pool manager")
	}
	reconcile()
	if n := rt.warm.Load(); n != 2 {
		t.Fatalf("after the cold start the pool started %d sandbox(es), want 2", n)
	}
}
