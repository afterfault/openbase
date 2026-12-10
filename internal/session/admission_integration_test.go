// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

// warmHost is slowStarts with a warm pool: a claim hands over a pooled
// sandbox at once; a pooled start fails at once (counted).
type warmHost struct {
	*slowStarts
	claims, warmStarts atomic.Int32
}

func (w *warmHost) StartWarm(context.Context, runtime.WarmLaunch) (runtime.Instance, error) {
	w.warmStarts.Add(1)
	return runtime.Instance{}, errors.New("no pooled starts in this test")
}

func (w *warmHost) Claim(_ context.Context, id, sessionID string) (runtime.Instance, error) {
	w.claims.Add(1)
	i := runtime.Instance{ID: id, SessionID: sessionID, Running: true, AgentURL: w.healthy}
	w.mu.Lock()
	w.sandboxes[id] = i
	w.mu.Unlock()
	return i, nil
}

func newWarmHost(t *testing.T, delay time.Duration) *warmHost {
	t.Helper()
	agent := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(agent.Close)
	return &warmHost{slowStarts: &slowStarts{delay: delay, healthy: agent.URL, sandboxes: map[string]runtime.Instance{}}}
}

var defaultPool = config.WarmPool{Name: "default", Size: 1, Min: 1, Max: 1, Viewport: contract.DefaultViewport, MaxAge: time.Hour}

func admissionConfig(maxStarting int, pools ...config.WarmPool) config.Config {
	cfg := config.Config{StartTimeout: 30 * time.Second, Starts: config.Starts{Attempts: 1}, Replica: config.Replica{ID: "r1"},
		MaxSessions: 10, MaxStarting: maxStarting, CapacityRetryAfter: 5 * time.Second, EgressDisabled: true}
	cfg.Warm = config.Pools{Parallel: 1, Pools: pools}
	return cfg
}

// addReady puts a ready pooled sandbox in pool under spec, as a pool
// manager would.
func addReady(t *testing.T, db *store.Store, rt *warmHost, pool, spec string) string {
	t.Helper()
	id := fmt.Sprintf("w%d", time.Now().UnixNano())
	runtimeID := "warm-" + id
	if err := db.AddWarm(t.Context(), id, pool, spec); err != nil {
		t.Fatal(err)
	}
	if err := db.WarmStarted(t.Context(), id, runtimeID, rt.healthy); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.WarmReady(t.Context(), id); err != nil || !ok {
		t.Fatalf("warm ready: %v %v", ok, err)
	}
	rt.mu.Lock()
	rt.sandboxes[runtimeID] = runtime.Instance{ID: runtimeID, Pool: pool, WarmID: id, Running: true, AgentURL: rt.healthy}
	rt.mu.Unlock()
	return id
}

func createIn(svc *Service, project string, viewport contract.Viewport) func(context.Context) (store.Session, error) {
	return func(ctx context.Context) (store.Session, error) {
		return svc.Create(ctx, store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, KeepAlive: true, Viewport: viewport})
	}
}

// A claim from a warm pool starts no browser, so the start cap does not hold
// it back: with OPENBASE_MAX_STARTING=1 and a slow cold start holding the
// one slot, a create the pool serves runs at once. A create the pool cannot
// serve is still refused.
func TestWarmClaimSkipsTheStartCap(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, err := db.CreateProject(t.Context(), "warm-cap", 10)
	if err != nil {
		t.Fatal(err)
	}
	rt := newWarmHost(t, 20*time.Second)
	svc := New(t.Context(), admissionConfig(1, defaultPool), db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noGateway{}
	addReady(t, db, rt, "default", svc.pools.spec["default"])

	wide := contract.Viewport{Width: 1920, Height: 1080} // no pool serves it
	cold := make(chan error, 1)
	go func() {
		_, err := createIn(svc, project, wide)(t.Context())
		cold <- err
	}()
	waitUntil(t, "the cold start to hold the start slot", func() bool {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return rt.starts == 1
	})

	began := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	r, err := createIn(svc, project, contract.DefaultViewport)(ctx)
	if err != nil || r.Status != store.Running {
		t.Fatalf("a create the pool serves, while a cold start holds the one slot: %v (status %s)", err, r.Status)
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("the warm create took %s", took)
	}
	if got, _ := db.Lookup(t.Context(), r.ID); got.StartPath != "warm" || rt.claims.Load() != 1 {
		t.Errorf("start path %q, %d claims; want warm, 1", got.StartPath, rt.claims.Load())
	}

	// The pool is empty now: a create it cannot serve meets the cap.
	_, err = createIn(svc, project, wide)(ctx)
	if !errors.Is(err, store.ErrStartCapacity) {
		t.Fatalf("a cold create over the cap: %v, want ErrStartCapacity", err)
	}
	_, err = createIn(svc, project, contract.DefaultViewport)(ctx)
	if !errors.Is(err, store.ErrStartCapacity) {
		t.Fatalf("a create the empty pool cannot serve, over the cap: %v, want ErrStartCapacity", err)
	}
	if _, err := svc.Release(ctx, project, r.ID); err != nil {
		t.Fatal(err)
	}
}

// A session admitted for the pool that must start cold after all (its
// browser was claimed by another create first) waits for a start slot, so
// the cap holds for cold starts; it starts once the slot is free.
func TestQueuedCreateWaitsForAStartSlot(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, err := db.CreateProject(t.Context(), "warm-queue", 10)
	if err != nil {
		t.Fatal(err)
	}
	rt := newWarmHost(t, 0)
	svc := New(t.Context(), admissionConfig(1, defaultPool), db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noGateway{}

	// One session holds the start slot; one is queued for the pool.
	holder, _, err := db.Admit(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, MaxStarting: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.Admit(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, MaxStarting: 1}); !errors.Is(err, store.ErrStartCapacity) {
		t.Fatalf("second admit: %v, want ErrStartCapacity", err)
	}
	queued, _, err := db.Admit(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, MaxStarting: 1, WarmFirst: true})
	if err != nil || queued.StartPath != store.StartQueued {
		t.Fatalf("warm-first admit: %v, start path %q", err, queued.StartPath)
	}
	// A queued session holds no slot.
	if _, _, err := db.Admit(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, MaxStarting: 2}); err != nil {
		t.Fatalf("with one slot held and one session queued, a cap of 2 refused: %v", err)
	}

	waited := make(chan error, 1)
	go func() { waited <- svc.startSlot(t.Context(), queued) }()
	select {
	case err := <-waited:
		t.Fatalf("the queued session started while the slots were held: %v", err)
	case <-time.After(time.Second):
	}
	if _, err := db.Finish(t.Context(), holder.ID, store.Failed, contract.FailureBrowserStart, "test"); err != nil {
		t.Fatal(err)
	}
	ses, err := db.Live(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range ses {
		if r.ID != queued.ID {
			if _, err := db.Finish(t.Context(), r.ID, store.Failed, contract.FailureBrowserStart, "test"); err != nil {
				t.Fatal(err)
			}
		}
	}
	select {
	case err := <-waited:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the queued session did not get the freed slot")
	}
	if got, _ := db.Lookup(t.Context(), queued.ID); got.StartPath != "" {
		t.Errorf("start path %q after taking the slot, want empty (it holds a slot)", got.StartPath)
	}
	// A wait that runs out of time says so.
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	again, _, err := db.Admit(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, MaxStarting: 1, WarmFirst: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.startSlot(ctx, again); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("startSlot past its deadline: %v", err)
	}
}

// Under the memory floor every create is refused with the capacity error
// and its Retry-After, warm or cold, and the pool starts no refill; a
// running session is left alone. Over it, creates are admitted again.
func TestMemoryGuard(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, err := db.CreateProject(t.Context(), "memory-guard", 10)
	if err != nil {
		t.Fatal(err)
	}
	rt := newWarmHost(t, 0)
	pool := defaultPool
	svc := New(t.Context(), admissionConfig(4, pool), db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noGateway{}
	svc.memoryFloor = 1 << 30
	setMeminfo(t, meminfoText(8<<20, 6<<20), nil) // 6 GiB available

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	running, err := createIn(svc, project, contract.Viewport{Width: 1920, Height: 1080})(ctx)
	if err != nil || running.Status != store.Running {
		t.Fatalf("create over the floor: %v (status %s)", err, running.Status)
	}
	addReady(t, db, rt, "default", svc.pools.spec["default"])

	setMeminfo(t, meminfoText(8<<20, 512<<10), nil) // 512 MiB available
	for _, vp := range []contract.Viewport{{Width: 1920, Height: 1080}, contract.DefaultViewport} {
		_, err := createIn(svc, project, vp)(ctx)
		var busy *store.Busy
		if !errors.Is(err, store.ErrMemoryCapacity) || !errors.As(err, &busy) || busy.RetryAfter != 5*time.Second {
			t.Fatalf("create %v under the floor: %v, want ErrMemoryCapacity with Retry-After", vp, err)
		}
	}
	if rt.claims.Load() != 0 {
		t.Error("a create under the floor claimed a warm browser")
	}
	var starts sync.WaitGroup
	defer starts.Wait()
	reconcile := func() {
		if err := svc.pools.reconcile(t.Context(), t.Context(), &starts); err != nil {
			t.Fatal(err)
		}
		starts.Wait()
	}
	// The pool wants a second browser (min 2) but must not start it.
	svc.pools.cfg[0].Min, svc.pools.cfg[0].Size, svc.pools.cfg[0].Max = 2, 2, 2
	reconcile()
	if n := rt.warmStarts.Load(); n != 0 {
		t.Fatalf("%d refills under the floor", n)
	}
	got, err := db.Lookup(t.Context(), running.ID)
	rt.mu.Lock()
	removed := slices.Clone(rt.removed)
	rt.mu.Unlock()
	if err != nil || got.Status != store.Running || len(removed) != 0 {
		t.Fatalf("the running session under the floor: %s, %v, removed %v", got.Status, err, removed)
	}

	setMeminfo(t, meminfoText(8<<20, 6<<20), nil)
	reconcile()
	if n := rt.warmStarts.Load(); n == 0 {
		t.Fatal("no refill once memory recovered")
	}
	r, err := createIn(svc, project, contract.DefaultViewport)(ctx)
	if err != nil || r.Status != store.Running {
		t.Fatalf("create once memory recovered: %v (status %s)", err, r.Status)
	}
}

// Browsers a pool no longer keeps are retired when the control plane
// starts, before any create: all of them with OPENBASE_WARM_POOL_SIZE=0 (no
// pool), those of a pool removed from OPENBASE_WARM_POOLS, those started
// under other settings, and those above what a smaller pool keeps ready.
func TestRetireStaleAtStart(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, err := db.CreateProject(t.Context(), "stale-pools", 10)
	if err != nil {
		t.Fatal(err)
	}
	rt := newWarmHost(t, 0)
	logger := slog.New(slog.DiscardHandler)
	// The earlier configuration: pools a and default, 20 ready browsers.
	before := New(t.Context(), admissionConfig(4, config.WarmPool{Name: "a", Size: 1, Min: 1, Max: 1, Viewport: contract.DefaultViewport, MaxAge: time.Hour}, defaultPool), db, rt, &fakeBlobs{}, logger)
	readyIDs := func() map[string]int {
		rows, err := db.Warms(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		n := map[string]int{}
		for _, w := range rows {
			if w.State == "ready" {
				n[w.Pool]++
			}
		}
		return n
	}
	fill := func() {
		for range 10 {
			addReady(t, db, rt, "a", before.pools.spec["a"])
			addReady(t, db, rt, "default", before.pools.spec["default"])
		}
		// A pooled sandbox of pool a with no row (a start that crashed).
		rt.mu.Lock()
		rt.sandboxes["orphan"] = runtime.Instance{ID: "orphan", Pool: "a", WarmID: "gone", Running: true}
		rt.mu.Unlock()
	}

	t.Run("size 0", func(t *testing.T) {
		fill()
		svc := New(t.Context(), admissionConfig(4), db, rt, &fakeBlobs{}, logger)
		svc.gateway = noGateway{}
		if err := svc.pools.retireStale(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := readyIDs(); len(n) != 0 {
			t.Fatalf("ready browsers left with no pool: %v", n)
		}
		waitUntil(t, "every pooled sandbox to be removed", func() bool {
			rt.mu.Lock()
			defer rt.mu.Unlock()
			for _, i := range rt.sandboxes {
				if i.Pool != "" {
					return false
				}
			}
			return true
		})
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		r, err := createIn(svc, project, contract.DefaultViewport)(ctx)
		if err != nil || rt.claims.Load() != 0 {
			t.Fatalf("create with no pool: %v, %d claims", err, rt.claims.Load())
		}
		if got, _ := db.Lookup(t.Context(), r.ID); got.StartPath != "cold" {
			t.Errorf("start path %q, want cold", got.StartPath)
		}
	})

	t.Run("pool removed, settings changed, pool shrunk", func(t *testing.T) {
		fill()
		// Pool a is gone; default keeps 2 (no ratio) under the same
		// settings; a third pool b has new browsers only.
		small := defaultPool
		small.Size, small.Min, small.Max = 2, 2, 2
		svc := New(t.Context(), admissionConfig(4, small, config.WarmPool{Name: "b", Size: 1, Min: 1, Max: 1, Headless: true, Viewport: contract.DefaultViewport, MaxAge: time.Hour}), db, rt, &fakeBlobs{}, logger)
		// A browser of b from before a settings change.
		addReady(t, db, rt, "b", "old-settings")
		if err := svc.pools.retireStale(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := readyIDs(); n["a"] != 0 || n["b"] != 0 || n["default"] != 2 {
			t.Fatalf("ready after start: %v; want default 2 and nothing else", n)
		}
		waitUntil(t, "the removed pool's sandboxes, with a row or none, to be removed", func() bool {
			rt.mu.Lock()
			defer rt.mu.Unlock()
			n := 0
			for _, i := range rt.sandboxes {
				if i.Pool != "" {
					n++
				}
			}
			_, orphan := rt.sandboxes["orphan"]
			return n == 2 && !orphan
		})
	})
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
