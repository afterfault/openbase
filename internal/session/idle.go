// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

// meterEvery is how often a running session's active seconds are appended
// to the usage ledger. The ledger carries the partial second between
// heartbeats, so the interval does not change the total.
const meterEvery = 15 * time.Second

// idle tracks one session's idle sleep in its lifecycle loop.
type idle struct {
	timeout time.Duration // 0: off
	// floor is when the session last became active here (ready, adopted or
	// resumed): the agent's idle time is never counted from before it, so a
	// session is not paused again the moment it resumes.
	floor                time.Time
	nextCheck, nextMeter time.Time
}

func newIdle(r store.Session, now time.Time) *idle {
	d := time.Duration(r.IdleTimeoutSec) * time.Second
	return &idle{timeout: d, floor: now, nextCheck: now.Add(d), nextMeter: now}
}

// step runs a running session's metering and idle sleep and returns when the
// loop must look again. container is the sandbox's runtime ID.
func (s *Service) step(l *live, r store.Session, i runtime.Instance, d *idle, now time.Time) time.Time {
	s.mu.Lock()
	paused, resume := l.paused, l.resume
	l.resume = false
	s.mu.Unlock()
	if paused {
		if !resume {
			return time.Time{}
		}
		if !s.resumeSandbox(l, r.ID, i.ID) {
			// Try again shortly; the client's dial waits meanwhile.
			s.mu.Lock()
			l.resume = true
			s.mu.Unlock()
			return now.Add(time.Second)
		}
		now = time.Now()
		d.floor, d.nextCheck, d.nextMeter = now, now.Add(d.timeout), now.Add(meterEvery)
	}
	if !now.Before(d.nextMeter) {
		ctx, cancel := context.WithTimeout(l.ctx, 3*time.Second)
		if err := s.db.MeterActive(ctx, r.ID, s.replica); err != nil && l.ctx.Err() == nil {
			s.logger.Warn("usage heartbeat will retry", "session_id", r.ID)
		}
		cancel()
		d.nextMeter = now.Add(meterEvery)
	}
	next := d.nextMeter
	if d.timeout > 0 {
		if !now.Before(d.nextCheck) {
			d.nextCheck = s.idleCheck(l, r, i, d, now)
		}
		s.mu.Lock()
		paused = l.paused
		s.mu.Unlock()
		if paused {
			return time.Time{}
		}
		next = minTime(next, d.nextCheck)
	}
	return next
}

// idleCheck asks the agent how long the session has had no client activity
// and pauses it once that reaches the timeout.
func (s *Service) idleCheck(l *live, r store.Session, i runtime.Instance, d *idle, now time.Time) time.Time {
	quiet, ok := s.quiet(l, r, i, d)
	if !ok {
		return now.Add(5 * time.Second)
	}
	if quiet < d.timeout {
		return now.Add(d.timeout - quiet)
	}
	// From here the gateway wakes the session on any client message, so a
	// message that arrives while the sandbox freezes is not lost: it waits
	// in the socket and thaws the sandbox. One that arrived since the first
	// look cancels the pause.
	s.announcePause(r.ID, true, now)
	if quiet, ok = s.quiet(l, r, i, d); !ok || quiet < d.timeout {
		s.announcePause(r.ID, false, time.Time{})
		return now.Add(time.Second)
	}
	if !s.pauseSandbox(l, r.ID, i.ID) {
		s.announcePause(r.ID, false, time.Time{})
		return now.Add(d.timeout)
	}
	return now.Add(d.timeout)
}

func (s *Service) quiet(l *live, r store.Session, i runtime.Instance, d *idle) (time.Duration, bool) {
	ctx, cancel := context.WithTimeout(l.ctx, 2*time.Second)
	defer cancel()
	var a contract.AgentActivity
	if err := s.agent(ctx, r.ID, i.AgentURL, contract.AgentPathActivity, &a); err != nil || a.IdleMS < 0 {
		return 0, false
	}
	return min(time.Duration(a.IdleMS)*time.Millisecond, time.Since(d.floor)), true
}

// pauseSandbox freezes the sandbox, then records the pause (and the active
// seconds up to it) in the ledger. Either failing leaves it running.
func (s *Service) pauseSandbox(l *live, id, container string) bool {
	p, ok := s.rt.(runtime.Pauser)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(l.ctx, 10*time.Second)
	defer cancel()
	if err := p.Pause(ctx, container); err != nil {
		s.logger.Warn("idle sleep could not pause the sandbox", "session_id", id, "error", err.Error())
		// A pause that timed out or failed midway may still have frozen it.
		s.unfreeze(p, id, container)
		return false
	}
	done, err := s.db.Pause(ctx, id, s.replica)
	if err != nil || !done {
		if err != nil {
			s.logger.Warn("idle sleep could not record the pause; thawing", "session_id", id, "error", err.Error())
		}
		s.unfreeze(p, id, container)
		return false
	}
	s.mu.Lock()
	l.paused = true
	s.mu.Unlock()
	s.logger.Info("session paused after idleTimeoutSec", "session_id", id)
	return true
}

// unfreeze thaws a sandbox whose pause was not recorded, on a fresh deadline:
// the pause's own may be what ran out.
func (s *Service) unfreeze(p runtime.Pauser, id, container string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 10*time.Second)
	defer cancel()
	if err := p.Resume(ctx, container); err != nil {
		s.logger.Warn("sandbox frozen by an unrecorded pause could not be thawed", "session_id", id, "error", err.Error())
		return false
	}
	return true
}

// adoptPaused reconciles an adopted session's sandbox with the store: one
// frozen by a pause its last owner never recorded (it failed or the replica
// died between the two) is thawed, because the store meters it as running
// and no client message would wake it. False: it is still frozen.
func (s *Service) adoptPaused(r store.Session, i runtime.Instance) bool {
	if !i.Paused || r.PausedAt != nil {
		return true
	}
	p, ok := s.rt.(runtime.Pauser)
	if !ok {
		return false
	}
	s.logger.Info("thawing a sandbox frozen by an unrecorded pause", "session_id", r.ID)
	return s.unfreeze(p, r.ID, i.ID)
}

// resumeSandbox thaws the sandbox, then records the resume. The ledger's
// active time restarts at the recorded resume.
func (s *Service) resumeSandbox(l *live, id, container string) bool {
	p, ok := s.rt.(runtime.Pauser)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(l.ctx, 10*time.Second)
	defer cancel()
	if err := p.Resume(ctx, container); err != nil {
		s.logger.Warn("idle sleep could not resume the sandbox", "session_id", id, "error", err.Error())
		return false
	}
	if _, err := s.db.Resume(ctx, id, s.replica); err != nil {
		// The sandbox runs but is still paused in the store, which meters
		// nothing for it; the caller retries until the resume is recorded.
		s.logger.Warn("resume could not be recorded; retrying", "session_id", id)
		return false
	}
	s.mu.Lock()
	l.paused = false
	s.mu.Unlock()
	s.announcePause(id, false, time.Time{})
	s.logger.Info("session resumed", "session_id", id)
	return true
}

// thaw resumes a paused sandbox that is ending, so its agent can save state
// and stop cleanly. The ledger is not told: the session ends paused.
func (s *Service) thaw(l *live, container string) {
	s.mu.Lock()
	paused := l.paused
	s.mu.Unlock()
	if !paused || container == "" {
		return
	}
	if p, ok := s.rt.(runtime.Pauser); ok {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 5*time.Second)
		_ = p.Resume(ctx, container)
		cancel()
	}
}

// announcePause tells this replica's gateway and the others' whether the
// session is paused, and for a pause since when (contract.PauseAware). A
// sequence number in the notification lets a replica drop one that arrives
// after a newer one.
func (s *Service) announcePause(id string, paused bool, since time.Time) {
	seq := time.Now().UnixNano()
	s.applyPause(id, paused, seq, since)
	state, at := "0", int64(0)
	if paused {
		state = "1"
	}
	if !since.IsZero() {
		at = since.UnixNano()
	}
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
	defer cancel()
	_ = s.db.Notify(ctx, "pause:"+id+":"+state+":"+strconv.FormatInt(seq, 10)+":"+strconv.FormatInt(at, 10))
}

func (s *Service) applyPause(id string, paused bool, seq int64, since time.Time) {
	s.mu.Lock()
	if seq <= s.pauseSeq[id] {
		s.mu.Unlock()
		return
	}
	s.pauseSeq[id] = seq
	s.mu.Unlock()
	if g, ok := s.gateway.(contract.PauseAware); ok {
		g.SetPaused(id, paused, since)
	}
}

// pauseSignal handles "pause:<id>:<0|1>:<seq>[:<since>]" from any replica
// (since, in UnixNano, is absent from a replica older than it; 0: none).
func (s *Service) pauseSignal(rest string) {
	f := strings.Split(rest, ":")
	if len(f) != 3 && len(f) != 4 || (f[1] != "0" && f[1] != "1") {
		return
	}
	seq, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil {
		return
	}
	var since time.Time
	if len(f) == 4 {
		at, err := strconv.ParseInt(f[3], 10, 64)
		if err != nil || at < 0 {
			return
		}
		if at > 0 {
			since = time.Unix(0, at)
		}
	}
	s.applyPause(f[0], f[1] == "1", seq, since)
}

// WakeSession resumes a session idle sleep paused (contract.SessionWaker).
// The owner may be another replica. It never blocks.
func (s *Service) WakeSession(id string) {
	s.mu.Lock()
	l := s.live[id]
	if l != nil {
		l.resume = true
		signal(l)
	}
	s.mu.Unlock()
	if l == nil {
		go func() {
			ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
			defer cancel()
			_ = s.db.Notify(ctx, "wake:"+id)
		}()
	}
}

// Awake resumes r if idle sleep paused it and waits up to 15 s for the
// resume, so a caller about to read the browser does not meet a frozen
// sandbox. A running session returns at once.
func (s *Service) Awake(ctx context.Context, r store.Session) (store.Session, error) {
	if r.PausedAt == nil {
		return r, nil
	}
	s.WakeSession(r.ID)
	for i := 0; i < 60 && r.PausedAt != nil; i++ {
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		cur, err := s.db.Get(ctx, r.ProjectID, r.ID)
		if err != nil {
			return r, err
		}
		r.PausedAt = cur.PausedAt
	}
	return r, nil
}

func (s *Service) wakeLocal(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.live[id]; l != nil {
		l.resume = true
		signal(l)
	}
}
