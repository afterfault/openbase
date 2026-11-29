// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/telemetry"
)

type ending struct {
	status string
	reason contract.FailureReason
	detail string
	// code is the sandbox's exit code, when the runtime reported one.
	code *int
}

func lost() ending {
	return ending{store.Failed, contract.FailureLost, "session container is missing", nil}
}
func exit(i runtime.Instance) ending {
	e := exitEnding(i)
	if i.Lost == "" && i.ExitCode != 0 {
		code := i.ExitCode
		e.code = &code
	}
	return e
}
func exitEnding(i runtime.Instance) ending {
	switch {
	case i.Lost != "":
		return ending{store.Failed, contract.FailureLost, i.Lost, nil}
	case i.OOMKilled:
		return ending{store.Failed, contract.FailureOOM, "session exceeded its memory limit", nil}
	case i.ExitCode == contract.AgentExitBrowserStart:
		return ending{store.Failed, contract.FailureBrowserStart, "Chromium failed to start", nil}
	case i.ExitCode == contract.AgentExitBrowserCrashed:
		return ending{store.Failed, contract.FailureBrowserCrashed, "Chromium crashed", nil}
	case i.ExitCode == contract.AgentExitOrphaned:
		return ending{store.Failed, contract.FailureLost, "the sandbox stopped itself: the control plane's heartbeat lapsed", nil}
	default:
		return ending{store.Failed, contract.FailureRuntime, fmt.Sprintf("session container exited with code %d", i.ExitCode), nil}
	}
}

// startDetail says why a sandbox did not start, for the session row and so
// for the create's error.
func startDetail(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "the session container was not ready within OPENBASE_SESSION_START_TIMEOUT"
	}
	msg := strings.TrimSpace(err.Error())
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	return "could not start session container: " + msg
}

func (s *Service) launch(ctx context.Context, r store.Session) (runtime.Launch, error) {
	digest := sha256.Sum256([]byte(s.signer.SigningKey(r.ID)))
	cfg := contract.SessionConfig{Viewport: r.Viewport, StartTimeoutMS: s.cfg.StartTimeout.Milliseconds(), DisableSoftwareWebGL: !r.SoftwareWebGL, BlockResources: r.BlockResources,
		SelfConnect: &contract.SelfConnect{ConnectURL: s.cfg.ConnectURL, SigningKeySHA256: hex.EncodeToString(digest[:])}}
	if r.ExtensionID != "" {
		cfg.Extensions = []contract.ExtensionRef{{ID: r.ExtensionID, ArchiveURL: s.cfg.InternalURL + "/internal/v1/sessions/" + r.ID + "/extensions/" + r.ExtensionID}}
	}
	if err := s.stateLaunch(ctx, r, &cfg); err != nil {
		return runtime.Launch{}, err
	}
	stealthLaunch(r, &cfg)
	l := runtime.Launch{SessionID: r.ID, Token: s.signer.AgentToken(r.ID), ControlURL: s.cfg.InternalURL, Config: cfg, KeepAlive: r.KeepAlive}
	if r.FunctionBridge {
		l.Config.FunctionSocket = contract.FunctionSocketPath
		l.FunctionVolume = "openbase-fn-" + r.ID
	}
	return l, nil
}

// retryMargin is the least time before the start deadline worth a second
// start: a container start that fails fast (a runtime or daemon error) is
// retried, one that used up the start timeout is not.
const retryMargin = 5 * time.Second

// retryStart reports whether a failed first start should be tried once more
// with a fresh sandbox, after removing the failed one. A refused setting,
// a release, a fork and a start with too little time left are not retried.
func (s *Service) retryStart(ctx context.Context, l *live, r store.Session, failed runtime.Instance, err error) bool {
	if err == nil || errors.Is(err, runtime.ErrUnsupported) || ctx.Err() != nil {
		return false
	}
	if d, ok := ctx.Deadline(); ok && time.Until(d) < retryMargin {
		return false
	}
	if _, fork := s.fork.starts.Load(r.ID); fork {
		return false
	}
	s.mu.Lock()
	released := l.release
	s.mu.Unlock()
	if released {
		return false
	}
	if failed.ID != "" {
		rm, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		if rmErr := s.rt.Remove(rm, failed.ID); rmErr != nil {
			s.logger.Warn("failed sandbox not removed; not retrying the start", "session_id", r.ID, "error", rmErr.Error())
			return false
		}
	}
	s.logger.Warn("session sandbox did not start; retrying once with a fresh one", "session_id", r.ID, "error", err.Error())
	return true
}

// startDetail is the failure detail a session keeps, and its create
// returns, when its sandbox could not be started.
func startDetail(err error) string {
	msg := err.Error()
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		msg = "the start timeout (OPENBASE_SESSION_START_TIMEOUT) passed before the container started"
		for _, step := range []string{"docker create", "docker start"} {
			if strings.HasPrefix(err.Error(), step+": ") {
				msg = step + " timed out: " + msg
			}
		}
	case startCause(msg) != "":
		msg = startCause(msg) + ": " + msg
	}
	const most = 300
	if len(msg) > most {
		msg = msg[:most] + "…"
	}
	return "could not start session container: " + msg
}

// startCauses name the host conditions a runtime error reports, by the
// lower-case phrases Docker, containerd and Kubernetes use for them.
var startCauses = []struct {
	cause   string
	phrases []string
}{
	{"out of memory on the session host", []string{"cannot allocate memory", "out of memory", "oomkilled", "insufficient memory"}},
	{"address pool exhausted", []string{"address pools have been fully subnetted", "non-overlapping ipv4 address pool", "no available ip", "no address available"}},
	{"ports exhausted", []string{"port is already allocated", "address already in use", "no available ports", "ports are not available"}},
	{"browser image missing (OPENBASE_BROWSER_IMAGE)", []string{"no such image", "pull access denied", "manifest unknown", "errimagepull", "imagepullbackoff", "image not known"}},
}

// startCause is the host condition a start error reports, or "".
func startCause(msg string) string {
	msg = strings.ToLower(msg)
	for _, c := range startCauses {
		for _, p := range c.phrases {
			if strings.Contains(msg, p) {
				return c.cause
			}
		}
	}
	return ""
}

func (s *Service) run(l *live, r store.Session, i runtime.Instance, fresh bool) {
	ready := false
	track := telemetry.TrackSession(l.id, r.Status == store.Running)
	defer func() {
		track.Close()
		s.mu.Lock()
		if s.live[l.id] == l {
			delete(s.live, l.id)
		}
		if !ready {
			close(l.ready)
		}
		close(l.done)
		s.mu.Unlock()
		l.markEnded()
	}()
	deadline := r.CreatedAt.Add(s.cfg.StartTimeout)
	if fresh {
		start, cancel := context.WithDeadline(l.ctx, deadline)
		start = track.StartSandbox(start)
		s.mu.Lock()
		l.cancelStart = cancel
		if l.release {
			cancel()
		}
		s.mu.Unlock()
		spec, err := s.launch(start, r)
		result := runtime.Instance{}
		if err == nil {
			var path string
			result, path, err = s.startSandbox(start, r, spec)
			if s.retryStart(start, l, r, result, err) {
				result, path, err = s.startSandbox(start, r, spec)
			}
			s.recordStartPath(r.ID, path)
		}
		track.SandboxStarted(err)
		s.mu.Lock()
		l.cancelStart = nil
		released := l.release
		s.mu.Unlock()
		cancel()
		i = result
		if l.ctx.Err() != nil {
			return
		}
		if released {
			s.finish(l, i.ID, ending{status: store.Completed})
			return
		}
		if err != nil && errors.Is(err, runtime.ErrUnsupported) {
			// The runtime cannot enforce a setting: the create is refused
			// with the reason, and nothing was started. The row keeps the
			// reason, so a replayed create gets the same refusal.
			s.finish(l, i.ID, ending{store.Failed, contract.FailureUnsupported, err.Error(), nil})
			return
		}
		if err != nil {
			s.logger.Warn("session sandbox did not start", "session_id", r.ID, "error", err.Error())
			end := ending{store.Failed, contract.FailureBrowserStart, startDetail(err), nil}
			if i.ID != "" {
				state, e := s.inspect(i.ID)
				if e == nil && !state.Running && (state.OOMKilled || state.ExitCode != 0) {
					end = exit(state)
				}
			}
			s.finish(l, i.ID, end)
			return
		}
		s.mu.Lock()
		l.sandbox = i.ID
		s.mu.Unlock()
	}
	// Settings an older agent would ignore rather than refuse: such a
	// session needs its agent to say it carries them before it starts.
	var needs []string
	if r.Status == store.Pending {
		e, err := s.openEgress(r)
		if err != nil {
			s.logger.Warn("session egress settings unreadable", "session_id", r.ID, "error", err.Error())
			s.finish(l, i.ID, ending{store.Failed, contract.FailureBrowserStart, "could not read the session's egress settings", nil})
			return
		}
		if e.Exit != "" {
			needs = append(needs, contract.AgentCapabilityExit)
		}
	}
	nextInspect := time.Now()
	var sleep *idle
	if l.paused {
		// Adopted while paused: this replica's gateway and the others learn
		// it from here.
		s.announcePause(r.ID, true, time.Time{})
	}
	for l.ctx.Err() == nil {
		now := time.Now()
		s.mu.Lock()
		release, disconnect, inspect, oom := l.release, l.disconnectAt, l.inspect, l.oom
		checkpointing, detail := l.checkpointing, l.endDetail
		l.inspect = false
		s.mu.Unlock()
		switch {
		case oom:
			s.finish(l, i.ID, exit(runtime.Instance{OOMKilled: true}))
			return
		case release || (!disconnect.IsZero() && !disconnect.After(now)):
			s.finish(l, i.ID, ending{status: store.Completed, detail: detail})
			return
		case !r.ExpiresAt.After(now) && !s.extended(l.ctx, &r, now):
			// keepAlive only governs disconnects: an expiry is a timeout.
			s.finish(l, i.ID, ending{status: store.TimedOut})
			return
		}
		if checkpointing {
			// A memory snapshot is ending the sandbox on purpose.
			nextInspect = now.Add(time.Second)
		} else if inspect || !now.Before(nextInspect) {
			state, err := s.inspect(i.ID)
			if errors.Is(err, contract.ErrNotFound) {
				s.finish(l, i.ID, lost())
				return
			}
			if err == nil {
				if !state.Running || state.OOMKilled {
					s.finish(l, i.ID, exit(state))
					return
				}
				i = state
				nextInspect = now.Add(sweepInterval)
			} else {
				nextInspect = now.Add(time.Second)
			}
		}
		next := minTime(nextInspect, r.ExpiresAt)
		if !disconnect.IsZero() {
			next = minTime(next, disconnect)
		}
		if r.Status == store.Pending {
			if !deadline.After(now) {
				s.finish(l, i.ID, ending{store.Failed, contract.FailureBrowserStart, "agent health check timed out", nil})
				return
			}
			// The agent holds ?wait=1 open until Chromium is ready (up to 1 s), so
			// readiness is pushed instead of found by the next poll. Release
			// cancels the wait through cancelStart; other wakes (OOM, inspect,
			// disconnect) are handled when the wait returns, within the hold.
			poll, cancel := context.WithDeadline(l.ctx, deadline)
			s.mu.Lock()
			l.cancelStart = cancel
			if l.release {
				cancel()
			}
			s.mu.Unlock()
			asked := time.Now()
			h, err := s.agentGet(poll, r.ID, i.AgentURL, contract.AgentPathHealth+"?wait=1", nil)
			s.mu.Lock()
			l.cancelStart = nil
			s.mu.Unlock()
			cancel()
			if err == nil {
				if missing := missingCapability(h, needs); missing != "" {
					s.logger.Warn("session image lacks a capability the session needs", "session_id", r.ID, "capability", missing)
					s.finish(l, i.ID, ending{store.Failed, contract.FailureUnsupported, capabilityRefusal(missing), nil})
					return
				}
			}
			if err == nil {
				write, cancel := context.WithTimeout(l.ctx, 3*time.Second)
				updated, e := s.db.Ready(write, r.ID, i.AgentURL)
				cancel()
				if e == nil {
					r = updated
					s.emit(r.ProjectID, "session.started", map[string]any{"sessionId": r.ID, "startedAt": r.RunningAt})
				} else if errors.Is(e, contract.ErrNotFound) {
					return
				}
			}
			next = minTime(next, minTime(nextHealthAsk(asked, time.Now()), deadline))
		}
		if r.Status == store.Running && !ready {
			close(l.ready)
			ready = true
			track.Ready()
		}
		if r.Status == store.Running {
			if sleep == nil {
				sleep = newIdle(r, time.Now())
			}
			if at := s.step(l, r, i, sleep, time.Now()); !at.IsZero() {
				next = minTime(next, at)
			}
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-l.ctx.Done():
			timer.Stop()
			return
		case <-l.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// markEnded says the session's row is final (or no longer this replica's).
func (l *live) markEnded() {
	l.endedOnce.Do(func() {
		if l.ended != nil {
			close(l.ended)
		}
	})
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
func (s *Service) inspect(id string) (runtime.Instance, error) {
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	return s.rt.Inspect(ctx, id)
}

// finish ends the session while this replica still owns it, then closes its
// clients on every replica and removes the sandbox. A replica that lost
// ownership leaves both to the new owner.
func (s *Service) finish(l *live, container string, end ending) {
	id := l.id
	crash := s.crashReport(id, end)
	if container != "" && l.ctx.Err() == nil {
		ctx, cancel := context.WithTimeout(l.ctx, 3*time.Second)
		s.sealOnEnd(ctx, id)
		cancel()
	}
	for l.ctx.Err() == nil {
		ctx, cancel := context.WithTimeout(l.ctx, 3*time.Second)
		done, err := s.db.FinishOwned(ctx, id, s.replica, end.status, end.reason, end.detail)
		cancel()
		if errors.Is(err, store.ErrNotOwner) {
			s.logger.Warn("session is owned by another replica; leaving it", "session_id", id)
			l.markEnded()
			return
		}
		if err == nil {
			reason := string(end.reason)
			if reason == "" {
				reason = strings.ToLower(end.status)
			}
			payload := map[string]any{"sessionId": id, "status": end.status, "reason": reason, "detail": end.detail, "endedAt": done.EndedAt}
			if crash != "" {
				payload["crashReportId"] = crash
			}
			s.emit(done.ProjectID, "session.ended", payload)
		}
		if err == nil || errors.Is(err, contract.ErrNotFound) {
			break
		}
		select {
		case <-l.ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
	// The row is final: a release waiting on it returns now, and the
	// sandbox is torn down after.
	l.markEnded()
	if l.ctx.Err() != nil {
		return
	}
	telemetry.SessionEnded(s.ctx, id, end.status, string(end.reason))
	s.ended(id)
	s.thaw(l, container)
	if container != "" {
		s.saveState(id, end)
	}
	if container != "" {
		// Not cancelled by Close: shutdown waits for the removal (Close waits
		// on wg) rather than abandoning it to dockerd half done, for a few
		// seconds; otherwise a removal gets the time a busy Docker host
		// needs. One that does not finish is left to the leader's sweep.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), removeTimeout)
		defer cancel()
		stop := context.AfterFunc(s.ctx, func() { time.AfterFunc(8*time.Second, cancel) })
		defer stop()
		if err := s.rt.Remove(ctx, container); err != nil && s.ctx.Err() == nil {
			s.logger.Warn("sandbox cleanup left for the sweep", "session_id", id, "error", err.Error())
		}
	}
}

// healthHold is how long an agent that supports ?wait=1 holds the request
// before answering "not ready" (agent healthWaitLimit is 1 s), less a margin.
const healthHold = 900 * time.Millisecond

// nextHealthAsk is when to ask a starting agent again after a health request
// sent at asked returned at now without readiness. A request the agent held
// for the full wait is asked again at once, so Chromium starts over 1 s lose
// no time; a quick answer (agent not listening yet, or an older agent that
// does not wait) is retried after 150 ms.
func nextHealthAsk(asked, now time.Time) time.Time {
	if now.Sub(asked) >= healthHold {
		return now
	}
	return now.Add(150 * time.Millisecond)
}

// extended reports whether the session's row now ends later than the run
// loop's copy (tool calls and session_extend move expires_at forward) and
// takes the new end.
func (s *Service) extended(ctx context.Context, r *store.Session, now time.Time) bool {
	cur, err := s.db.Lookup(ctx, r.ID)
	if err != nil || !cur.ExpiresAt.After(now) {
		return false
	}
	r.ExpiresAt = cur.ExpiresAt
	return true
}
