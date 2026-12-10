// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

// Live fork (Docker): new sessions that start with a running session's
// cookies and open tabs, while it keeps running. The source's agent reads its
// cookie jar, its tabs, each tab's top-frame localStorage and sessionStorage
// and, as the fork asks (ForkOptions.Carry), the top frame's IndexedDB, form
// fields and scroll position (not Cache Storage or iframe storage); each fork
// is created as any session (from the warm pool when one matches) and its
// agent writes that state into its browser before the fork is reported
// running. Forks never persist a context: they are read-only copies.

// ErrForkAsleep refuses a fork of a session frozen by idle sleep.
var ErrForkAsleep = errors.New("the session is asleep (idleTimeoutSec); connect to it to wake it, then fork")

// ForkOptions are a live fork's request settings.
type ForkOptions struct {
	// Wait is how long a fork refused only because of sessions that are
	// starting waits (forkMayWait): for a start slot
	// (OPENBASE_MAX_STARTING), or for the memory guard, which counts each
	// start still pending. A fork refused for any other reason fails at
	// once.
	Wait time.Duration
	// Carry is the page state the seed carries (contract.CarryItems);
	// empty carries cookies, tabs and DOM storage only.
	Carry []string
	// Started, when set, is called once for each fork as soon as it is
	// running with its seed applied, from the fork's own goroutine.
	Started func(Fork)
}

// Fork is a started live fork. Carried is what its seed brought, as its
// agent reported it; nil when the fork is a copy of a memory checkpoint or
// its agent reported nothing.
type Fork struct {
	Session store.Session
	Carried *contract.Carried
}

// liveForks is the Service's live-fork state; its zero value works.
type liveForks struct {
	// mu guards waiters, the wake-up channels of the fork calls waiting
	// for a start slot (oldest first), and calls, how many of them each
	// project has ("" counts them all).
	mu      sync.Mutex
	waiters []chan struct{}
	calls   map[string]int
	// demand is when a create that is not a fork was last refused for
	// start capacity (UnixNano; 0: none waiting).
	demand atomic.Int64
	// carried holds what each fork's agent reported, by session ID, from
	// its start until ForkLive reads it.
	carried sync.Map
	// admits tells a fork call, by fork session ID, how Create's admission
	// of that fork went (a chan error), so the call tries its next fork
	// only then.
	admits sync.Map
	// until holds, by fork session ID, when its call's wait ends: a fork
	// admitted for a warm pool that has to start cold after all waits for
	// its start slot until then (startSlot).
	until sync.Map
}

// forkPoll is about how often a fork call waiting for a start slot tries
// again when no start on this replica ended (one on another replica may
// have); each wait is jittered by a quarter either way. A variable for
// tests.
var forkPoll = time.Second

const (
	// maxWaitingCalls and maxWaitingCallsPerProject bound the fork calls
	// of this replica, and of one project, that wait for a start slot at
	// once. A call over either does not wait: its forks that find no slot
	// fail as with waitSec 0.
	maxWaitingCalls           = 64
	maxWaitingCallsPerProject = 4
	// seedFresh is how old a call's snapshot may be when a fork is
	// admitted; a fork that waited longer gets a fresh one.
	seedFresh = 10 * time.Second
)

// ForkLive starts n forks of a running session with the settings in p.
func (s *Service) ForkLive(ctx context.Context, project, id string, n int, p store.CreateParams, o ForkOptions) ([]Fork, error) {
	if _, live := s.liveCheckpointer(); live {
		started, err := s.forkSnapshot(ctx, project, id, n, p)
		out := make([]Fork, len(started))
		for i, r := range started {
			out[i] = Fork{Session: r}
			if o.Started != nil {
				o.Started(out[i])
			}
		}
		return out, err
	}
	if s.cfg.Runtime != config.RuntimeDocker {
		return nil, refuse("live fork needs the Docker runtime; on Modal use POST /v1/x/sessions/{id}/checkpoint and fork the checkpoint")
	}
	if n < 1 || n > MaxForks {
		return nil, ErrForkCount
	}
	read := func(ctx context.Context) (contract.Seed, error) {
		src, err := s.db.Get(ctx, project, id)
		if err != nil {
			return contract.Seed{}, err
		}
		if src.Status != store.Running || src.AgentURL == "" {
			return contract.Seed{}, contract.ErrNotRunning
		}
		if src.PausedAt != nil {
			return contract.Seed{}, ErrForkAsleep
		}
		return s.snapshot(ctx, src, o.Carry)
	}
	seed, err := read(ctx)
	if err != nil {
		return nil, err
	}
	return s.startForks(ctx, project, id, n, p, &forkSeed{seed: seed, at: time.Now(), fresh: seedFresh, read: read}, o)
}

// forkSeed is a fork call's snapshot, shared by its forks: one value, read
// again (read) for the forks admitted once it is older than fresh.
type forkSeed struct {
	seed  contract.Seed
	at    time.Time
	fresh time.Duration
	read  func(context.Context) (contract.Seed, error)
}

// current is the seed for the fork about to be admitted.
func (f *forkSeed) current(ctx context.Context) (contract.Seed, error) {
	if f.read != nil && time.Since(f.at) > f.fresh {
		seed, err := f.read(ctx)
		if err != nil {
			return seed, err
		}
		f.seed, f.at = seed, time.Now()
	}
	return f.seed, nil
}

// startForks creates n sessions that each take the call's seed. Their
// admissions run one at a time, each after the one before was admitted
// or refused for good; their starts run at once. A fork the start cap or
// the memory guard refuses waits (forkWait) until o.Wait has passed, then
// the forks after it are each tried once.
func (s *Service) startForks(ctx context.Context, project, id string, n int, p store.CreateParams, seed *forkSeed, o ForkOptions) ([]Fork, error) {
	create := s.Create
	if s.fork.create != nil {
		create = s.fork.create
	}
	deadline := time.Now().Add(o.Wait)
	out := make([]Fork, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	w := forkWait{s: s, project: project}
	defer w.leave()
	var stop error // the forks not tried yet fail with it
	for i := 0; i < n; i++ {
		if stop != nil {
			errs[i] = stop
			continue
		}
		for {
			cur, err := seed.current(ctx)
			if err != nil {
				errs[i], stop = err, err
				break
			}
			q := p
			q.ID, q.IdempotencyKey = uuid.NewString(), ""
			q.StartReserve = s.startReserve()
			admitted := make(chan error, 1)
			s.forkq.admits.Store(q.ID, admitted)
			s.forkq.until.Store(q.ID, deadline)
			s.fork.seeds.Store(q.ID, cur)
			done := make(chan struct{})
			wg.Go(func() {
				defer close(done)
				// Only for a fork refused before its sandbox started; the
				// start takes the seed itself.
				defer s.fork.seeds.Delete(q.ID)
				defer s.forkq.carried.Delete(q.ID)
				defer s.forkq.admits.Delete(q.ID)
				defer s.forkq.until.Delete(q.ID)
				// Once admitted, the start runs to its end even when the
				// caller goes away, so a fork never runs without its seed.
				r, err := create(context.WithoutCancel(ctx), q)
				out[i].Session, errs[i] = r, err
				if err != nil {
					return
				}
				if c, ok := s.forkq.carried.Load(q.ID); ok {
					out[i].Carried = c.(*contract.Carried)
				}
				if o.Started != nil {
					o.Started(out[i])
				}
			})
			select {
			case err = <-admitted:
			case <-done:
				err = errs[i]
			}
			if !forkMayWait(err) {
				break // admitted, or refused for good
			}
			<-done
			again, gone := w.wait(ctx, deadline)
			if gone {
				stop = errs[i]
			}
			if !again {
				break
			}
		}
	}
	wg.Wait()
	started := make([]Fork, 0, n)
	var first error
	for i := range out {
		if errs[i] == nil {
			started = append(started, out[i])
		} else if first == nil {
			first = errs[i]
		}
	}
	if len(started) == 0 {
		return nil, first
	}
	s.emit(project, "session.forked", map[string]any{"sessionId": id, "forks": len(started)})
	return started, first
}

// forkMayWait reports whether a fork's create was refused for something
// that passes as starts end: the start cap, or the memory guard, which
// counts every start still pending at a working set (a call's own forks
// among them) and lets the next one in once they run. On a host that
// really is low on memory the fork fails when the call's wait is over.
func forkMayWait(err error) bool {
	return errors.Is(err, store.ErrStartCapacity) || errors.Is(err, store.ErrMemoryCapacity)
}

// forkWait is a fork call's place among the calls waiting for a start
// slot, taken at its first wait and kept until the call ends.
type forkWait struct {
	s       *Service
	project string
	held    bool
	denied  bool
	wake    chan struct{}
}

// wait waits for a start slot to be freed on this replica (startEnded) or
// for a jittered forkPoll, at most until deadline. It reports whether to
// try again, and gone when the caller went away. A call over the waiting
// caps (maxWaitingCalls, maxWaitingCallsPerProject) does not wait.
func (w *forkWait) wait(ctx context.Context, deadline time.Time) (again, gone bool) {
	left := time.Until(deadline)
	if left <= 0 || w.denied {
		return false, false
	}
	q := &w.s.forkq
	q.mu.Lock()
	if !w.held {
		if q.calls == nil {
			q.calls = map[string]int{}
		}
		if q.calls[""] >= maxWaitingCalls || q.calls[w.project] >= maxWaitingCallsPerProject {
			q.mu.Unlock()
			w.denied = true
			return false, false
		}
		q.calls[""]++
		q.calls[w.project]++
		w.held, w.wake = true, make(chan struct{}, 1)
	}
	q.waiters = append(q.waiters, w.wake)
	q.mu.Unlock()
	t := time.NewTimer(min(left, forkPoll*3/4+rand.N(forkPoll/2))) // #nosec G404 -- poll jitter, not a secret
	defer t.Stop()
	select {
	case <-ctx.Done():
		w.dequeue(true)
		return false, true
	case <-w.wake:
		return true, false
	case <-t.C:
		w.dequeue(false)
		return true, false
	}
}

// dequeue takes the call out of the waiters. A wake-up it got meanwhile
// goes on to the next call when pass, as the call will not use it.
func (w *forkWait) dequeue(pass bool) {
	q := &w.s.forkq
	q.mu.Lock()
	q.waiters = slices.DeleteFunc(q.waiters, func(c chan struct{}) bool { return c == w.wake })
	q.mu.Unlock()
	select {
	case <-w.wake:
		if pass {
			w.s.startEnded()
		}
	default:
	}
}

// leave gives up the call's place among the waiting calls.
func (w *forkWait) leave() {
	if !w.held {
		return
	}
	w.dequeue(true)
	q := &w.s.forkq
	q.mu.Lock()
	for _, k := range []string{"", w.project} {
		if q.calls[k]--; q.calls[k] <= 0 {
			delete(q.calls, k)
		}
	}
	q.mu.Unlock()
	w.held = false
}

// startEnded wakes the fork call that has waited longest for a start slot:
// a session on this replica is no longer starting.
func (s *Service) startEnded() {
	s.forkq.mu.Lock()
	defer s.forkq.mu.Unlock()
	if len(s.forkq.waiters) == 0 {
		return
	}
	w := s.forkq.waiters[0]
	s.forkq.waiters = s.forkq.waiters[1:]
	select {
	case w <- struct{}{}:
	default:
	}
}

// startDemand is how long a create refused for start capacity keeps waiting
// forks to one slot less: long enough for its client to try again after
// Retry-After.
func (s *Service) startDemand() time.Duration {
	return max(2*s.cfg.CapacityRetryAfter, 10*time.Second)
}

// startReserve is the start slots a waiting fork leaves to other creates.
func (s *Service) startReserve() int {
	at := s.forkq.demand.Load()
	if at == 0 || time.Since(time.Unix(0, at)) > s.startDemand() {
		return 0
	}
	return 1
}

// noteStart records how Create's admission went. A live fork's call learns
// it (liveForks.admits); for any other create, a refusal for start
// capacity makes waiting forks leave it a slot until it is admitted (or
// startDemand passes).
func (s *Service) noteStart(p store.CreateParams, err error) {
	if p.ID == "" {
		s.noteDemand(err)
		return
	}
	if c, ok := s.forkq.admits.LoadAndDelete(p.ID); ok {
		c.(chan error) <- err
		return
	}
	if _, fork := s.fork.seeds.Load(p.ID); fork {
		return
	}
	s.noteDemand(err)
}

func (s *Service) noteDemand(err error) {
	switch {
	case errors.Is(err, store.ErrStartCapacity):
		s.forkq.demand.Store(time.Now().UnixNano())
	case err == nil:
		s.forkq.demand.Store(0)
	}
}

// forkSnapshot is a live fork on a runtime that checkpoints live
// (Firecracker): a checkpoint of the running source, whose sandbox is paused
// only while it is written, then n forks of it. Each fork is a copy of the
// whole machine, so it keeps everything the source's browser held, not only
// what the agent's seed carries. The checkpoint is deleted once the forks
// started: nothing else can fork it, and the forks no longer need its files.
func (s *Service) forkSnapshot(ctx context.Context, project, id string, n int, p store.CreateParams) ([]store.Session, error) {
	if n < 1 || n > MaxForks {
		return nil, ErrForkCount
	}
	c, err := s.Checkpoint(ctx, project, id)
	if err != nil {
		return nil, err
	}
	// As for a seeded fork, a caller that disconnects does not cut the
	// starts short.
	bg := context.WithoutCancel(ctx)
	started, err := s.Fork(bg, project, c.ID, n, p)
	if derr := s.DeleteCheckpoint(bg, project, c.ID); derr != nil {
		s.logger.Warn("live fork's checkpoint not deleted", "session_id", id, "checkpoint_id", c.ID, "error", derr.Error())
	}
	if len(started) > 0 {
		s.emit(project, "session.forked", map[string]any{"sessionId": id, "forks": len(started)})
	}
	return started, err
}

// snapshot reads the source's state from its agent, with the page state in
// carry.
func (s *Service) snapshot(ctx context.Context, src store.Session, carry []string) (contract.Seed, error) {
	var seed contract.Seed
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	path := contract.AgentPathSnapshot + "?" + url.Values{"carry": {strings.Join(carry, ",")}}.Encode()
	resp, err := s.agentRequest(ctx, src, http.MethodGet, path, nil)
	if err != nil {
		return seed, fmt.Errorf("fork snapshot: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return seed, fmt.Errorf("fork snapshot: agent returned HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&seed); err != nil {
		return seed, errors.New("fork snapshot: invalid answer from the agent")
	}
	// Page state over the caps is left out and reported; only a malformed
	// seed fails the fork.
	seed.FitPageState()
	if err := seed.Validate(); err != nil {
		return seed, fmt.Errorf("fork snapshot: %w", err)
	}
	return seed, nil
}

// plantSeed writes a fork's state into its new sandbox and returns what its
// agent reports it carried (nil from an agent that reports nothing), bounded
// (contract.Carried.Clean): the sandbox is not trusted. It
// waits for the agent to listen (a cold start's agent may not yet) until ctx
// ends. The request has no overall timeout of its own: the agent bounds its
// work, which waits a moment for pages to load when it sets form fields.
func (s *Service) plantSeed(ctx context.Context, i runtime.Instance, l runtime.Launch, seed contract.Seed) (*contract.Carried, error) {
	body, err := contract.MarshalSeed(seed)
	if err != nil {
		return nil, err
	}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, i.AgentURL+contract.AgentPathSeed, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+l.Token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := stateClient.Do(req) // #nosec G704 -- address recorded from the runtime, redirects disabled.
		if err == nil {
			var carried *contract.Carried
			if resp.StatusCode == http.StatusOK {
				var c contract.Carried
				if json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&c) == nil {
					c.Clean(seed)
					carried = &c
				}
			}
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return carried, nil
			}
			if resp.StatusCode != http.StatusServiceUnavailable {
				return nil, fmt.Errorf("fork seed: agent returned HTTP %d", resp.StatusCode)
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("fork seed: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}
