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
	"net/http"
	"net/url"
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
	// Wait is how long a fork refused only because too many sessions are
	// starting (OPENBASE_MAX_STARTING) waits for a start slot. A fork
	// refused for any other reason fails at once.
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
	// mu guards freed, closed when a start on this replica ends.
	mu    sync.Mutex
	freed chan struct{}
	// demand is when a create that is not a fork was last refused for
	// start capacity (UnixNano; 0: none waiting).
	demand atomic.Int64
	// carried holds what each fork's agent reported, by session ID, from
	// its start until ForkLive reads it.
	carried sync.Map
}

// startPoll is how often a fork waiting for a start slot tries again when no
// start on this replica ended (one on another replica may have).
const startPoll = time.Second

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
	src, err := s.db.Get(ctx, project, id)
	if err != nil {
		return nil, err
	}
	if src.Status != store.Running || src.AgentURL == "" {
		return nil, contract.ErrNotRunning
	}
	if src.PausedAt != nil {
		return nil, ErrForkAsleep
	}
	seed, err := s.snapshot(ctx, src, o.Carry)
	if err != nil {
		return nil, err
	}
	return s.startForks(ctx, project, id, n, p, seed, o)
}

// startForks creates n sessions that each take seed, at once, each waiting
// for a start slot until o.Wait has passed when the start cap refuses it.
func (s *Service) startForks(ctx context.Context, project, id string, n int, p store.CreateParams, seed contract.Seed, o ForkOptions) ([]Fork, error) {
	create := s.Create
	if s.fork.create != nil {
		create = s.fork.create
	}
	deadline := time.Now().Add(o.Wait)
	out := make([]Fork, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			q := p
			q.ID, q.IdempotencyKey = uuid.NewString(), ""
			s.fork.seeds.Store(q.ID, seed)
			// Only for a fork refused before its sandbox started; the start
			// takes the seed itself.
			defer s.fork.seeds.Delete(q.ID)
			defer s.forkq.carried.Delete(q.ID)
			out[i].Session, errs[i] = s.startFork(ctx, create, q, deadline)
			if errs[i] != nil {
				return
			}
			if c, ok := s.forkq.carried.Load(q.ID); ok {
				out[i].Carried = c.(*contract.Carried)
			}
			if o.Started != nil {
				o.Started(out[i])
			}
		})
	}
	wg.Wait()
	started := out[:0]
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

// startFork creates one fork. A refusal because too many sessions are
// starting is tried again when a start ends (or every startPoll) until
// deadline or until the caller goes away; once admitted, the start runs to
// its end even when the caller disconnects, so a fork never runs without its
// seed. While a create that is not a fork was refused for start capacity a
// moment ago, the fork leaves one start slot to it (liveForks.demand).
func (s *Service) startFork(ctx context.Context, create func(context.Context, store.CreateParams) (store.Session, error), q store.CreateParams, deadline time.Time) (store.Session, error) {
	for {
		freed := s.startFreed()
		q.StartReserve = s.startReserve()
		r, err := create(context.WithoutCancel(ctx), q)
		if !errors.Is(err, store.ErrStartCapacity) {
			return r, err
		}
		left := time.Until(deadline)
		if left <= 0 {
			return r, err
		}
		t := time.NewTimer(min(left, startPoll))
		select {
		case <-ctx.Done():
			t.Stop()
			return r, err
		case <-freed:
			t.Stop()
		case <-t.C:
		}
	}
}

// startFreed returns a channel closed when a start on this replica next
// ends (startEnded).
func (s *Service) startFreed() <-chan struct{} {
	s.forkq.mu.Lock()
	defer s.forkq.mu.Unlock()
	if s.forkq.freed == nil {
		s.forkq.freed = make(chan struct{})
	}
	return s.forkq.freed
}

// startEnded wakes the forks waiting for a start slot: a session on this
// replica is no longer starting.
func (s *Service) startEnded() {
	s.forkq.mu.Lock()
	defer s.forkq.mu.Unlock()
	if s.forkq.freed != nil {
		close(s.forkq.freed)
		s.forkq.freed = nil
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

// noteStart records how a create that is not a live fork was admitted: a
// refusal for start capacity makes waiting forks leave it a slot until it
// is admitted (or startDemand passes).
func (s *Service) noteStart(p store.CreateParams, err error) {
	if _, fork := s.fork.seeds.Load(p.ID); fork && p.ID != "" {
		return
	}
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
	if err := seed.Validate(); err != nil {
		return seed, fmt.Errorf("fork snapshot: %w", err)
	}
	return seed, nil
}

// plantSeed writes a fork's state into its new sandbox and returns what its
// agent reports it carried (nil from an agent that reports nothing). It
// waits for the agent to listen (a cold start's agent may not yet) until ctx
// ends. The request has no overall timeout of its own: the agent bounds its
// work, which waits a moment for pages to load when it sets form fields.
func (s *Service) plantSeed(ctx context.Context, i runtime.Instance, l runtime.Launch, seed contract.Seed) (*contract.Carried, error) {
	body, err := json.Marshal(seed)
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
