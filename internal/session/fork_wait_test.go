// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

// testSeed is a fork call's seed that never goes stale.
func testSeed() *forkSeed { return &forkSeed{} }

// startCap is a fake admission with OPENBASE_MAX_STARTING = limit: a create
// is refused for start capacity while limit (less its StartReserve) are
// starting; an admitted one starts for took, then frees its slot as the
// lifecycle does. Like Create, it tells the fork call how its admission
// went (noteStart).
type startCap struct {
	s              *Service
	limit          int
	took           time.Duration
	mu             sync.Mutex
	starting, most int
	// inflight counts admissions in progress (mostInflight at most).
	inflight, mostInflight int
	calls, refusals        atomic.Int32
	reserved               atomic.Int32
	cancelledCreates       atomic.Int32
	// refusal is what a create over the limit is refused with
	// (store.ErrStartCapacity when nil).
	refusal error
}

func (c *startCap) create(ctx context.Context, p store.CreateParams) (store.Session, error) {
	c.calls.Add(1)
	if p.StartReserve > 0 {
		c.reserved.Add(1)
	}
	c.mu.Lock()
	c.inflight++
	c.mostInflight = max(c.mostInflight, c.inflight)
	if c.starting >= c.limit-p.StartReserve {
		c.inflight--
		c.mu.Unlock()
		c.refusals.Add(1)
		err := &store.Busy{Err: cmp.Or(c.refusal, store.ErrStartCapacity), RetryAfter: 5 * time.Second, Limit: c.limit}
		c.s.noteStart(p, err)
		return store.Session{}, err
	}
	c.starting++
	c.most = max(c.most, c.starting)
	c.inflight--
	c.mu.Unlock()
	c.s.noteStart(p, nil)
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
	forks, err := c.s.startForks(context.Background(), "p1", "src", 20, store.CreateParams{ProjectID: "p1"}, testSeed(),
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

// The memory guard counts each start still pending, a call's own forks
// among them, so a fork it refuses waits as for a start slot and gets in
// once the forks before it run. Without a wait it fails with that refusal.
func TestForksWaitForTheMemoryGuard(t *testing.T) {
	c := newStartCap(2, 40*time.Millisecond)
	c.refusal = store.ErrMemoryCapacity
	forks, err := c.s.startForks(context.Background(), "p1", "src", 8, store.CreateParams{ProjectID: "p1"}, testSeed(), ForkOptions{Wait: 30 * time.Second})
	if err != nil || len(forks) != 8 {
		t.Fatalf("started %d of 8 with room for 2 pending starts at a time: %v", len(forks), err)
	}
	if c.refusals.Load() == 0 {
		t.Fatal("no fork was refused: the guard was never reached")
	}
	if c.most > 2 {
		t.Fatalf("%d pending at once with room for 2", c.most)
	}
	forks, err = c.s.startForks(context.Background(), "p1", "src", 8, store.CreateParams{ProjectID: "p1"}, testSeed(), ForkOptions{})
	if !errors.Is(err, store.ErrMemoryCapacity) || len(forks) == 0 || len(forks) == 8 {
		t.Fatalf("without a wait: %d of 8 started, error %v; want some started and the memory refusal", len(forks), err)
	}
}

// A refusal for anything but starts in flight (the deployment's or the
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
		forks, err := s.startForks(context.Background(), "p1", "src", 5, store.CreateParams{}, testSeed(), ForkOptions{Wait: time.Minute})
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
	forks, err := c.s.startForks(context.Background(), "p1", "src", 2, store.CreateParams{}, testSeed(), ForkOptions{Wait: 1500 * time.Millisecond})
	took := time.Since(began)
	if len(forks) != 0 || !errors.Is(err, store.ErrStartCapacity) || took < 1400*time.Millisecond || took > 3*time.Second {
		t.Fatalf("%d forks after %s: %v", len(forks), took, err)
	}
	c = newStartCap(0, 0)
	if _, err := c.s.startForks(context.Background(), "p1", "src", 3, store.CreateParams{}, testSeed(), ForkOptions{}); !errors.Is(err, store.ErrStartCapacity) || c.calls.Load() != 3 {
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
	forks, err := c.s.startForks(ctx, "p1", "src", 6, store.CreateParams{}, testSeed(), ForkOptions{Wait: time.Minute})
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
	forks, err := c.s.startForks(context.Background(), "p1", "src", 6, store.CreateParams{}, testSeed(), ForkOptions{Wait: 10 * time.Second})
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
	forks, err := s.startForks(context.Background(), "p1", "src", 3, store.CreateParams{}, testSeed(), ForkOptions{Started: func(f Fork) {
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
	seed := contract.Seed{Carry: []string{contract.CarryForms}, Cookies: json.RawMessage(`[{"name":"a"}]`), Tabs: []contract.SeedTab{{URL: "https://a.test/"}}}
	c, err := s.plantSeed(context.Background(), i, l, seed)
	if err != nil || c == nil || c.Cookies != 1 || c.Tabs != 1 || c.Forms == nil || c.Forms.Fields != 2 || len(c.Skipped) != 1 {
		t.Fatalf("report %+v: %v", c, err)
	}
	answer, delay = "", 0
	if c, err := s.plantSeed(context.Background(), i, l, contract.Seed{}); err != nil || c != nil {
		t.Fatalf("an agent that reports nothing: %+v, %v", c, err)
	}
}

// A fork call has one admission in flight at a time: its next fork is
// tried once the one before was admitted or refused for good.
func TestForkCallAdmitsOneAtATime(t *testing.T) {
	c := newStartCap(3, 30*time.Millisecond)
	forks, err := c.s.startForks(context.Background(), "p1", "src", 12, store.CreateParams{}, testSeed(), ForkOptions{Wait: 10 * time.Second})
	if err != nil || len(forks) != 12 || c.mostInflight != 1 {
		t.Fatalf("%d forks, %d admissions at once: %v", len(forks), c.mostInflight, err)
	}
}

// A start that ends wakes one waiting call, not all of them: no burst of
// admission attempts.
func TestStartEndWakesOneCall(t *testing.T) {
	c := newStartCap(1, 200*time.Millisecond)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if _, err := c.s.startForks(context.Background(), fmt.Sprint("p", i), "src", 1, store.CreateParams{}, testSeed(), ForkOptions{Wait: 10 * time.Second}); err != nil {
				t.Error(err)
			}
		})
	}
	time.Sleep(700 * time.Millisecond)
	// 8 first tries; then one per start that ended (at 200, 400 and 600
	// ms). The one-second poll has not come yet.
	if n := c.calls.Load(); n > 8+3 {
		t.Fatalf("%d admission attempts in 700 ms", n)
	}
	wg.Wait()
	if c.most > 1 {
		t.Fatalf("%d started at once", c.most)
	}
}

// At most maxWaitingCallsPerProject calls of a project and maxWaitingCalls
// of the replica wait for a start slot; a call over either fails its forks
// at once with the start-capacity refusal, as with waitSec 0.
func TestWaitingCallsAreBounded(t *testing.T) {
	c := newStartCap(0, 0) // every create is refused
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wait := func(project string) {
		wg.Go(func() {
			_, _ = c.s.startForks(ctx, project, "src", 2, store.CreateParams{}, testSeed(), ForkOptions{Wait: time.Minute})
		})
	}
	waiting := func() int {
		c.s.forkq.mu.Lock()
		defer c.s.forkq.mu.Unlock()
		return c.s.forkq.calls[""]
	}
	settle := func(want int) {
		for deadline := time.Now().Add(5 * time.Second); waiting() != want; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d calls waiting, want %d", waiting(), want)
			}
		}
	}
	quick := func(project string) {
		began := time.Now()
		forks, err := c.s.startForks(ctx, project, "src", 2, store.CreateParams{}, testSeed(), ForkOptions{Wait: time.Minute})
		var busy *store.Busy
		if len(forks) != 0 || !errors.As(err, &busy) || !errors.Is(err, store.ErrStartCapacity) || busy.RetryAfter == 0 || time.Since(began) > 200*time.Millisecond {
			t.Fatalf("call over the cap for %s: %d forks in %s: %v", project, len(forks), time.Since(began), err)
		}
	}
	for range maxWaitingCallsPerProject {
		wait("p1")
	}
	settle(maxWaitingCallsPerProject)
	quick("p1")
	for i := range maxWaitingCalls - maxWaitingCallsPerProject {
		wait(fmt.Sprintf("q%d", i))
	}
	settle(maxWaitingCalls)
	quick("fresh")
	cancel()
	wg.Wait()
	if n := waiting(); n != 0 || len(c.s.forkq.waiters) != 0 || len(c.s.forkq.calls) != 0 {
		t.Fatalf("left behind: %d calls, %d waiters, %v", n, len(c.s.forkq.waiters), c.s.forkq.calls)
	}
}

// The forks of a call share one seed: its page state is held once.
func TestForkCallSharesOneSeed(t *testing.T) {
	s := &Service{}
	idb := json.RawMessage(`["` + strings.Repeat("x", 1<<20) + `"]`)
	var mu sync.Mutex
	held := map[*byte]bool{}
	s.fork.create = func(_ context.Context, p store.CreateParams) (store.Session, error) {
		v, _ := s.fork.seeds.Load(p.ID)
		mu.Lock()
		held[unsafe.SliceData(v.(contract.Seed).Tabs[0].IndexedDB)] = true
		mu.Unlock()
		return store.Session{ID: p.ID}, nil
	}
	seed := &forkSeed{seed: contract.Seed{Tabs: []contract.SeedTab{{URL: "https://a.test/", IndexedDB: idb}}}}
	if forks, err := s.startForks(context.Background(), "p1", "src", 10, store.CreateParams{}, seed, ForkOptions{}); err != nil || len(forks) != 10 {
		t.Fatal(err)
	}
	if len(held) != 1 || !held[unsafe.SliceData(idb)] {
		t.Fatalf("%d copies of the page state", len(held))
	}
}

// A fork admitted after its call's snapshot got older than fresh starts
// from a new snapshot, shared by the forks after it; when the source can
// no longer be read, the forks left fail with that error and the started
// ones stay.
func TestWaitingForksGetAFreshSeed(t *testing.T) {
	c := newStartCap(1, 120*time.Millisecond)
	var reads atomic.Int32
	seen := map[string]bool{}
	var mu sync.Mutex
	create := c.s.fork.create
	c.s.fork.create = func(ctx context.Context, p store.CreateParams) (store.Session, error) {
		v, _ := c.s.fork.seeds.Load(p.ID)
		r, err := create(ctx, p)
		if err == nil {
			mu.Lock()
			seen[v.(contract.Seed).Tabs[0].URL] = true
			mu.Unlock()
		}
		return r, err
	}
	seed := &forkSeed{seed: contract.Seed{Tabs: []contract.SeedTab{{URL: "v0"}}}, at: time.Now(), fresh: 200 * time.Millisecond,
		read: func(context.Context) (contract.Seed, error) {
			n := reads.Add(1)
			return contract.Seed{Tabs: []contract.SeedTab{{URL: fmt.Sprint("v", n)}}}, nil
		}}
	forks, err := c.s.startForks(context.Background(), "p1", "src", 5, store.CreateParams{}, seed, ForkOptions{Wait: 10 * time.Second})
	if err != nil || len(forks) != 5 {
		t.Fatalf("%d forks: %v", len(forks), err)
	}
	// 5 forks 120 ms apart: about 600 ms, so the seed was read again a
	// few times, not once per fork attempt.
	if n := reads.Load(); n < 1 || n > 3 || !seen["v0"] || !seen[fmt.Sprint("v", n)] {
		t.Fatalf("%d reads, seeds used %v", n, seen)
	}

	gone := errors.New("source gone")
	c = newStartCap(1, 150*time.Millisecond)
	seed = &forkSeed{seed: contract.Seed{Tabs: []contract.SeedTab{{URL: "v0"}}}, at: time.Now(), fresh: 50 * time.Millisecond,
		read: func(context.Context) (contract.Seed, error) { return contract.Seed{}, gone }}
	forks, err = c.s.startForks(context.Background(), "p1", "src", 4, store.CreateParams{}, seed, ForkOptions{Wait: 10 * time.Second})
	if len(forks) != 1 || !errors.Is(err, gone) {
		t.Fatalf("source gone: %d forks: %v", len(forks), err)
	}
}

// A report from a fork's sandbox is bounded before the control plane keeps
// or returns it: entries, items, reasons, text and counts.
func TestPlantSeedBoundsAHostileReport(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`{"cookies":-5,"tabs":1000,"localStorage":1,"sessionStorage":0,"indexeddb":{"databases":99999,"records":-1},"skipped":[`)
	for i := range 2000 {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, `{"item":"x\u001b[31m","tab":%d,"reason":"limit","count":-9}`, i)
		if i%20 == 0 {
			fmt.Fprintf(&sb, `,{"item":"indexeddb","tab":-3,"what":"\u001b[2J%s","reason":"limit","count":5}`, strings.Repeat("漢", 200))
		}
	}
	sb.WriteString(`]}`)
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(sb.String())) }))
	defer agent.Close()
	s := &Service{}
	seed := contract.Seed{Carry: []string{contract.CarryIndexedDB}, Tabs: []contract.SeedTab{{URL: "https://a.test/"}}}
	c, err := s.plantSeed(context.Background(), runtime.Instance{AgentURL: agent.URL}, runtime.Launch{}, seed)
	if err != nil || c == nil {
		t.Fatal(err)
	}
	if c.Cookies != 0 || c.Tabs != 1 || c.LocalStorage != 0 || c.IndexedDB.Databases != contract.MaxCarryDatabases || c.IndexedDB.Records != 0 || len(c.Skipped) != contract.MaxCarrySkips {
		t.Fatalf("report %+v", *c)
	}
	for _, k := range c.Skipped {
		if k.Item != "indexeddb" || k.Tab != 0 || len(k.What) > contract.MaxCarryWhat || strings.ContainsRune(k.What, 0x1b) {
			t.Fatalf("skip %+v", k)
		}
	}
}

// A source whose page state is over the caps when it reaches the control
// plane still forks: that state is left out and reported as a limit skip,
// with its cookies, tabs and DOM storage kept. Only a malformed seed fails.
func TestSnapshotLeavesOutPageStateOverTheCaps(t *testing.T) {
	var answer string
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(answer)) }))
	defer agent.Close()
	s := &Service{signer: auth.NewSigner("test-secret")}
	src := store.Session{ID: "src", AgentURL: agent.URL}
	big := `["` + strings.Repeat("<", contract.MaxCarryIndexedDBBytes) + `"]`
	answer = `{"cookies":[{"name":"a"}],"tabs":[{"url":"https://a.test/","local":[["k","v"]],"indexedDB":` + big + `,"forms":["x"]}],"carry":["indexeddb","forms"]}`
	seed, err := s.snapshot(context.Background(), src, contract.CarryItems)
	if err != nil {
		t.Fatal(err)
	}
	if len(seed.Tabs) != 1 || seed.Tabs[0].IndexedDB != nil || seed.Tabs[0].Forms == nil || len(seed.Tabs[0].Local) != 1 || len(seed.Cookies) == 0 ||
		len(seed.Skipped) != 1 || seed.Skipped[0] != (contract.CarrySkip{Item: "indexeddb", Tab: 0, Reason: "limit", Count: 1}) {
		t.Fatalf("seed: %d tabs, skipped %+v", len(seed.Tabs), seed.Skipped)
	}
	answer = `{"tabs":[{"url":"https://a.test/","indexedDB":{"not":"a list"}}]}`
	if _, err := s.snapshot(context.Background(), src, contract.CarryItems); err == nil {
		t.Fatal("a malformed seed was accepted")
	}
}
