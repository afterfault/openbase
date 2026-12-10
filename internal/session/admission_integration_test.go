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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
	spec := svc.pools.spec["default"]
	addReady(t, db, rt, "default", spec)

	// One session holds the start slot; one is queued for the pool.
	holder, _, err := db.Admit(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, MaxStarting: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.Admit(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, MaxStarting: 1}); !errors.Is(err, store.ErrStartCapacity) {
		t.Fatalf("second admit: %v, want ErrStartCapacity", err)
	}
	queued, _, err := db.Admit(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, MaxStarting: 1, WarmFirst: true, WarmPool: "default", WarmSpec: spec})
	if err != nil || queued.StartPath != store.StartQueued+":default" {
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
	again, _, err := db.Admit(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, MaxStarting: 1, WarmFirst: true, WarmPool: "default", WarmSpec: spec})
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
	svc.memoryFloor, svc.workingSet = 1<<30, 768<<20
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

// syncLog is a log sink tests read while the service writes to it.
type syncLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// hookHost is warmHost with hooks: it counts cold starts in flight, can
// fail a claim (claim), hand a claimed sandbox another agent (claimAgent),
// and fail pooled starts with warmErr.
type hookHost struct {
	*warmHost
	inflight, maxInflight atomic.Int32
	claim                 func() error
	claimAgent            string
	warmErr               error
}

func newHookHost(t *testing.T, delay time.Duration) *hookHost {
	return &hookHost{warmHost: newWarmHost(t, delay)}
}

func (h *hookHost) Start(ctx context.Context, l runtime.Launch) (runtime.Instance, error) {
	n := h.inflight.Add(1)
	defer h.inflight.Add(-1)
	for {
		m := h.maxInflight.Load()
		if n <= m || h.maxInflight.CompareAndSwap(m, n) {
			break
		}
	}
	return h.slowStarts.Start(ctx, l)
}

func (h *hookHost) StartWarm(ctx context.Context, l runtime.WarmLaunch) (runtime.Instance, error) {
	if h.warmErr != nil {
		h.warmStarts.Add(1)
		return runtime.Instance{}, h.warmErr
	}
	return h.warmHost.StartWarm(ctx, l)
}

func (h *hookHost) Claim(ctx context.Context, id, sessionID string) (runtime.Instance, error) {
	if h.claim != nil {
		if err := h.claim(); err != nil {
			return runtime.Instance{}, err
		}
	}
	i, err := h.warmHost.Claim(ctx, id, sessionID)
	if h.claimAgent != "" {
		i.AgentURL = h.claimAgent
		h.mu.Lock()
		h.sandboxes[id] = i
		h.mu.Unlock()
	}
	return i, err
}

func (h *hookHost) coldStarts() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.starts
}

// netHost is hookHost reporting free session networks.
type netHost struct {
	*hookHost
	free atomic.Int32
}

func (h *netHost) SessionNetworks(context.Context) (runtime.Networks, error) {
	return runtime.Networks{Free: int(h.free.Load())}, nil
}

// switchMeminfo makes /proc/meminfo readable while the service runs; the
// returned func changes the available memory.
func switchMeminfo(t *testing.T, availableKB int64) func(int64) {
	var text atomic.Pointer[string]
	set := func(kb int64) {
		s := meminfoText(8<<20, kb)
		text.Store(&s)
	}
	set(availableKB)
	prev := meminfo
	meminfo = func() ([]byte, error) { return []byte(*text.Load()), nil }
	t.Cleanup(func() { meminfo = prev })
	return set
}

// A session whose warm claim fails to start is retried cold, and the cold
// retry takes a start slot: with OPENBASE_MAX_STARTING=1 a second cold
// start is refused while it runs, and never two cold starts run at once.
func TestRetryAfterWarmClaimTakesAStartSlot(t *testing.T) {
	prev := startBackoff
	startBackoff = func(int) time.Duration { return 10 * time.Millisecond }
	t.Cleanup(func() { startBackoff = prev })
	db, _ := storetest.Postgres(t)
	project, _ := db.CreateProject(t.Context(), "retry-slot", 10)
	rt := newHookHost(t, 8*time.Second)
	rt.fault, rt.sick = "exit", "http://sick.invalid"
	rt.claimAgent = rt.sick // the claimed browser exits while starting
	cfg := admissionConfig(1, defaultPool)
	cfg.Starts.Attempts = 2
	svc := New(t.Context(), cfg, db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noGateway{}
	addReady(t, db, rt.warmHost, "default", svc.pools.spec["default"])

	go func() { _, _ = createIn(svc, project, contract.DefaultViewport)(t.Context()) }()
	waitUntil(t, "the cold retry to be in flight", func() bool { return rt.inflight.Load() == 1 })
	live, _ := db.Live(t.Context())
	for _, r := range live {
		if got, _ := db.Lookup(t.Context(), r.ID); got.StartPath != "" {
			t.Errorf("the cold retry's row has start path %q; want empty (it holds a slot)", got.StartPath)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, err := createIn(svc, project, contract.Viewport{Width: 1920, Height: 1080})(ctx)
	if !errors.Is(err, store.ErrStartCapacity) {
		t.Errorf("a cold create while the retry holds the one slot: %v, want ErrStartCapacity", err)
	}
	if n := rt.maxInflight.Load(); n > 1 {
		t.Errorf("%d cold starts at once with OPENBASE_MAX_STARTING=1", n)
	}
}

// With the start cap full and a ready browser in the pool, a create whose
// settings no pool serves is refused at once.
func TestStartCapRefusesCreatesNoPoolServes(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, _ := db.CreateProject(t.Context(), "no-pool-serves", 10)
	rt := newHookHost(t, 20*time.Second)
	svc := New(t.Context(), admissionConfig(1, defaultPool), db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noGateway{}
	addReady(t, db, rt.warmHost, "default", svc.pools.spec["default"])
	wide := contract.Viewport{Width: 1920, Height: 1080}
	go func() { _, _ = createIn(svc, project, wide)(t.Context()) }()
	waitUntil(t, "the holder's cold start", func() bool { return rt.inflight.Load() == 1 })
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	began := time.Now()
	_, err := createIn(svc, project, wide)(ctx)
	if !errors.Is(err, store.ErrStartCapacity) || time.Since(began) > time.Second {
		t.Fatalf("a create no pool serves, start cap full: %v after %s; want ErrStartCapacity at once", err, time.Since(began))
	}
	if rt.claims.Load() != 0 {
		t.Errorf("%d claims", rt.claims.Load())
	}
}

// A burst against one ready browser with the start cap full: the pool
// serves one, and every other create is refused at once.
func TestStartCapBurstAgainstOneReadyBrowser(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, _ := db.CreateProject(t.Context(), "burst-one-ready", 50)
	rt := newHookHost(t, 20*time.Second)
	cfg := admissionConfig(1, defaultPool)
	cfg.MaxSessions = 40
	svc := New(t.Context(), cfg, db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noGateway{}
	addReady(t, db, rt.warmHost, "default", svc.pools.spec["default"])
	go func() { _, _ = createIn(svc, project, contract.Viewport{Width: 1920, Height: 1080})(t.Context()) }()
	waitUntil(t, "the holder's cold start", func() bool { return rt.inflight.Load() == 1 })
	var refused, served, other atomic.Int32
	var slowest atomic.Int64
	var wg sync.WaitGroup
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for range 20 {
		wg.Go(func() {
			began := time.Now()
			_, err := createIn(svc, project, contract.DefaultViewport)(ctx)
			switch {
			case err == nil:
				served.Add(1)
			case errors.Is(err, store.ErrStartCapacity):
				refused.Add(1)
				if d := int64(time.Since(began)); d > slowest.Load() {
					slowest.Store(d)
				}
			default:
				other.Add(1)
			}
		})
	}
	wg.Wait()
	if served.Load() != 1 || refused.Load() != 19 || other.Load() != 0 {
		t.Fatalf("20 creates against 1 ready browser: served %d, refused %d, other %d; want 1, 19, 0", served.Load(), refused.Load(), other.Load())
	}
	if d := time.Duration(slowest.Load()); d > 2*time.Second {
		t.Errorf("a refusal took %s", d)
	}
}

// A create admitted for the pool whose claim then fails waits for a start
// slot at most startWait, and is then refused like a create the start cap
// refuses at admission (429 with Retry-After); a retry with its idempotency
// key is a new create.
func TestWarmFirstMissIsRefusedAfterTheWait(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, _ := db.CreateProject(t.Context(), "warm-first-miss", 10)
	rt := newHookHost(t, 20*time.Second)
	rt.claim = func() error { return errors.New("the pooled sandbox is gone") }
	svc := New(t.Context(), admissionConfig(1, defaultPool), db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noGateway{}
	addReady(t, db, rt.warmHost, "default", svc.pools.spec["default"])
	go func() { _, _ = createIn(svc, project, contract.Viewport{Width: 1920, Height: 1080})(t.Context()) }()
	waitUntil(t, "the holder's cold start", func() bool { return rt.inflight.Load() == 1 })

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	began := time.Now()
	_, err := svc.Create(ctx, store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, Viewport: contract.DefaultViewport, IdempotencyKey: "miss-1"})
	took := time.Since(began)
	var busy *store.Busy
	if !errors.Is(err, store.ErrStartCapacity) || !errors.As(err, &busy) || busy.RetryAfter != 5*time.Second {
		t.Fatalf("a warm-first create whose claim failed, no slot free: %v; want ErrStartCapacity with Retry-After", err)
	}
	if took < startWait || took > startWait+3*time.Second {
		t.Errorf("refused after %s; want about %s", took, startWait)
	}
	if n := rt.coldStarts(); n != 1 {
		t.Errorf("%d cold starts; want only the holder's", n)
	}
	if _, err := db.Retry(t.Context(), project, "miss-1"); !errors.Is(err, contract.ErrNotFound) {
		t.Errorf("the refused create still answers its idempotency key: %v", err)
	}
}

// A session queued for the pool whose claim fails does not start cold
// while the host is under its memory floor, even with a start slot free:
// after startWait it is refused for memory.
func TestQueuedStartWaitsForMemory(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, _ := db.CreateProject(t.Context(), "queued-memory", 10)
	rt := newHookHost(t, time.Second)
	svc := New(t.Context(), admissionConfig(1, defaultPool), db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noGateway{}
	svc.memoryFloor, svc.workingSet = 1<<30, 768<<20
	setAvailable := switchMeminfo(t, 6<<20)
	holder := make(chan error, 1)
	rt.claim = func() error {
		if err := <-holder; err != nil { // the holder is running: its slot is free
			return err
		}
		setAvailable(256 << 10)
		return errors.New("the pooled sandbox is gone")
	}
	addReady(t, db, rt.warmHost, "default", svc.pools.spec["default"])
	go func() {
		_, err := createIn(svc, project, contract.Viewport{Width: 1920, Height: 1080})(t.Context())
		holder <- err
		close(holder)
	}()
	waitUntil(t, "the holder's cold start", func() bool { return rt.inflight.Load() == 1 })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, err := createIn(svc, project, contract.DefaultViewport)(ctx)
	if !errors.Is(err, store.ErrMemoryCapacity) {
		t.Fatalf("a queued start under the floor: %v, want ErrMemoryCapacity", err)
	}
	if n := rt.coldStarts(); n != 1 {
		t.Errorf("%d cold starts under the memory floor besides the holder's", n-1)
	}
}

// A session served from the pool holds no start slot while its browser
// gets ready: a cold create is admitted beside it with
// OPENBASE_MAX_STARTING=1.
func TestWarmClaimHoldsNoStartSlot(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, _ := db.CreateProject(t.Context(), "warm-no-slot", 10)
	rt := newHookHost(t, 0)
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(release) })
	rt.claimAgent = slow.URL
	svc := New(t.Context(), admissionConfig(1, defaultPool), db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noGateway{}
	addReady(t, db, rt.warmHost, "default", svc.pools.spec["default"])
	go func() { _, _ = createIn(svc, project, contract.DefaultViewport)(t.Context()) }()
	waitUntil(t, "the warm session to be pending on its claimed browser", func() bool {
		live, _ := db.Live(t.Context())
		for _, r := range live {
			if got, _ := db.Lookup(t.Context(), r.ID); got.Status == store.Pending && got.StartPath == "warm" {
				return true
			}
		}
		return false
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	r, err := createIn(svc, project, contract.Viewport{Width: 1920, Height: 1080})(ctx)
	if err != nil || r.Status != store.Running {
		t.Fatalf("a cold create beside a pending warm session, cap 1: %v (status %s)", err, r.Status)
	}
}

// Just above the floor, a burst is admitted only as far as the memory
// fits: each create counts the working set of every session admitted and
// not yet running. A running session is in the host's reading already and
// is not counted again. Refills obey the same rule.
func TestMemoryGuardBurst(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, _ := db.CreateProject(t.Context(), "memory-burst", 20)
	rt := newHookHost(t, 3*time.Second)
	pool := defaultPool
	pool.Size, pool.Min, pool.Max = 3, 3, 3
	cfg := admissionConfig(10, pool)
	cfg.Warm.Parallel = 3
	svc := New(t.Context(), cfg, db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noGateway{}
	const mibKB = 1 << 10 // a MiB in /proc/meminfo's kB
	svc.memoryFloor, svc.workingSet = 1<<30, 768<<20
	setAvailable := switchMeminfo(t, 1024*mibKB+3*768*mibKB+100*mibKB) // room for 3

	var admitted, refused, other atomic.Int32
	var wg sync.WaitGroup
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for range 8 {
		wg.Go(func() {
			_, err := createIn(svc, project, contract.Viewport{Width: 1920, Height: 1080})(ctx)
			switch {
			case err == nil:
				admitted.Add(1)
			case errors.Is(err, store.ErrMemoryCapacity):
				refused.Add(1)
			default:
				other.Add(1)
				t.Logf("create: %v", err)
			}
		})
	}
	wg.Wait()
	if admitted.Load() != 3 || refused.Load() != 5 || other.Load() != 0 {
		t.Fatalf("burst of 8 with room for 3: admitted %d, refused %d, other %d", admitted.Load(), refused.Load(), other.Load())
	}

	// The 3 sessions run now, so the host's reading has them: room for 1
	// is room for 1 refill, however lately they started.
	setAvailable(1024*mibKB + 1*768*mibKB + 100*mibKB)
	var starts sync.WaitGroup
	if err := svc.pools.reconcile(t.Context(), t.Context(), &starts); err != nil {
		t.Fatal(err)
	}
	starts.Wait()
	if n := rt.warmStarts.Load(); n != 1 {
		t.Fatalf("%d refills with room for 1", n)
	}
}

// A pool refills up to its size, but grows past it only into session
// networks still free; a refill the address pools refuse is skipped
// quietly, with one log line, and no backoff.
func TestPoolGrowthWaitsForNetworks(t *testing.T) {
	db, _ := storetest.Postgres(t)
	rt := &netHost{hookHost: newHookHost(t, 0)}
	rt.warmErr = errors.New("docker network create: Error response from daemon: all predefined address pools have been fully subnetted")
	pool := defaultPool
	pool.Size, pool.Min, pool.Max = 1, 3, 4
	cfg := admissionConfig(4, pool)
	cfg.Warm.Parallel = 4
	logs := &syncLog{}
	svc := New(t.Context(), cfg, db, rt, &fakeBlobs{}, slog.New(slog.NewTextHandler(logs, nil)))
	svc.gateway = noGateway{}
	var starts sync.WaitGroup
	reconcile := func() {
		t.Helper()
		if err := svc.pools.reconcile(t.Context(), t.Context(), &starts); err != nil {
			t.Fatal(err)
		}
		starts.Wait()
	}
	reconcile()
	reconcile()
	if n := rt.warmStarts.Load(); n != 2 {
		t.Fatalf("%d pooled starts with no network free; want 2, one per check, up to the size", n)
	}
	st := svc.pools.Status()[0]
	if st.Failures != 0 || !st.BackoffUntil.IsZero() {
		t.Errorf("a refill without a network counted as a failure: %+v", st)
	}
	if n := strings.Count(logs.String(), "growth paused"); n != 1 || strings.Contains(logs.String(), "failed to start") {
		t.Errorf("%d pause lines; log: %s", n, logs.String())
	}
	rt.free.Store(5)
	reconcile()
	if n := rt.warmStarts.Load(); n != 5 {
		t.Fatalf("%d pooled starts once networks are free; want 2 + 3", n)
	}
}

// With no pool configured, browsers an earlier configuration left still
// starting, or half claimed by a replica that died, are cleaned up, and the
// pool manager stops once none are left.
func TestNoPoolCleansUpLeftovers(t *testing.T) {
	db, dsn := storetest.Postgres(t)
	rt := newWarmHost(t, 0)
	old := New(t.Context(), admissionConfig(4, defaultPool), db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	spec := old.pools.spec["default"]
	if err := db.AddWarm(t.Context(), "wstart", "default", spec); err != nil {
		t.Fatal(err)
	}
	if err := db.WarmStarted(t.Context(), "wstart", "warm-wstart", rt.healthy); err != nil {
		t.Fatal(err)
	}
	claimed := addReady(t, db, rt, "default", spec)
	if _, err := db.ClaimWarm(t.Context(), "default", spec, "gone-session"); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), "UPDATE warm_sandboxes SET claimed_at=now()-interval '2 minutes' WHERE id=$1", claimed); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.sandboxes["warm-wstart"] = runtime.Instance{ID: "warm-wstart", Pool: "default", WarmID: "wstart", Running: true, AgentURL: rt.healthy}
	rt.mu.Unlock()

	svc := New(t.Context(), admissionConfig(4), db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noGateway{}
	if err := svc.pools.retireStale(t.Context()); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { svc.pools.run(t.Context()); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the cleanup did not finish")
	}
	rt.mu.Lock()
	var left []string
	for id, i := range rt.sandboxes {
		if i.Pool != "" {
			left = append(left, id)
		}
	}
	rt.mu.Unlock()
	rows, _ := db.Warms(t.Context())
	if len(left) != 0 || len(rows) != 0 {
		t.Fatalf("left with no pool configured: sandboxes %v, rows %d", left, len(rows))
	}
}

// A ready browser whose retirement at start is refused because another
// replica is claiming it is left to that replica.
func TestRetireStaleSparesAClaimInFlight(t *testing.T) {
	db, dsn := storetest.Postgres(t)
	rt := newWarmHost(t, 0)
	old := New(t.Context(), admissionConfig(4, defaultPool), db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	id := addReady(t, db, rt, "default", old.pools.spec["default"])
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	// The other replica's claim holds the row.
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), "SELECT id FROM warm_sandboxes WHERE id=$1 FOR UPDATE", id); err != nil {
		t.Fatal(err)
	}
	svc := New(t.Context(), admissionConfig(4), db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	if err := svc.pools.retireStale(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second) // the background removals
	rt.mu.Lock()
	_, still := rt.sandboxes["warm-"+id]
	removed := slices.Clone(rt.removed)
	rt.mu.Unlock()
	if !still {
		t.Fatalf("the sandbox another replica is claiming was removed (removed %v)", removed)
	}
}

// Start retires the browsers no pool keeps before it returns, so the first
// create cannot take one.
func TestStartRetiresBeforeServing(t *testing.T) {
	db, _ := storetest.Postgres(t)
	rt := newWarmHost(t, 0)
	old := New(t.Context(), admissionConfig(4, defaultPool), db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	for range 3 {
		addReady(t, db, rt, "default", old.pools.spec["default"])
	}
	logs := &syncLog{}
	svc := New(t.Context(), admissionConfig(4), db, rt, &fakeBlobs{}, slog.New(slog.NewTextHandler(logs, nil)))
	if err := svc.Start(t.Context(), noGateway{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	if !strings.Contains(logs.String(), "removing warm browsers the pools no longer keep") {
		t.Fatalf("Start returned before retiring the old pool's browsers: %s", logs.String())
	}
	rows, err := db.Warms(t.Context())
	if err != nil || len(rows) != 0 {
		t.Fatalf("pool rows after Start: %d, %v", len(rows), err)
	}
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
