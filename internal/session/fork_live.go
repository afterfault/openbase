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
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

// Live fork (Docker): new sessions that start with a running session's
// cookies and open tabs, while it keeps running. The source's agent reads its
// cookie jar, its tabs and each tab's top-frame localStorage and
// sessionStorage (not IndexedDB, Cache Storage or iframe storage); each fork is created as any session (from
// the warm pool when one matches) and its agent writes that state into its
// browser before the fork is reported running. Forks never persist a
// context: they are read-only copies.

// ErrForkAsleep refuses a fork of a session frozen by idle sleep.
var ErrForkAsleep = errors.New("the session is asleep (idleTimeoutSec); connect to it to wake it, then fork")

// ForkLive starts n forks of a running session with the settings in p.
func (s *Service) ForkLive(ctx context.Context, project, id string, n int, p store.CreateParams) ([]store.Session, error) {
	if _, live := s.liveCheckpointer(); live {
		return s.forkSnapshot(ctx, project, id, n, p)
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
	seed, err := s.snapshot(ctx, src)
	if err != nil {
		return nil, err
	}
	create := s.Create
	if s.fork.create != nil {
		create = s.fork.create
	}
	out := make([]store.Session, n)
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
			// A caller that disconnects must not cut a cold start short of
			// its seed: the fork would start blank and keep running.
			out[i], errs[i] = create(context.WithoutCancel(ctx), q)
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

// snapshot reads the source's state from its agent.
func (s *Service) snapshot(ctx context.Context, src store.Session) (contract.Seed, error) {
	var seed contract.Seed
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := s.agentRequest(ctx, src, http.MethodGet, contract.AgentPathSnapshot, nil)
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

// plantSeed writes a fork's state into its new sandbox. It waits for the
// agent to listen (a cold start's agent may not yet) until ctx ends.
func (s *Service) plantSeed(ctx context.Context, i runtime.Instance, l runtime.Launch, seed contract.Seed) error {
	body, err := json.Marshal(seed)
	if err != nil {
		return err
	}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, i.AgentURL+contract.AgentPathSeed, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+l.Token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := s.http.Do(req) // #nosec G704 -- address recorded from the runtime, redirects disabled.
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			if resp.StatusCode != http.StatusServiceUnavailable {
				return fmt.Errorf("fork seed: agent returned HTTP %d", resp.StatusCode)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("fork seed: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}
