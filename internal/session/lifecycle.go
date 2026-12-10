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

// launch is the sandbox launch of a session whose start may take timeout.
func (s *Service) launch(ctx context.Context, r store.Session, timeout time.Duration) (runtime.Launch, error) {
	digest := sha256.Sum256([]byte(s.signer.SigningKey(r.ID)))
	cfg := contract.SessionConfig{Viewport: r.Viewport, StartTimeoutMS: timeout.Milliseconds(), DisableSoftwareWebGL: !r.SoftwareWebGL, BlockResources: r.BlockResources, Audio: r.Audio, Camera: r.Camera, WebMCP: s.cfg.WebMCP,
		SelfConnect: &contract.SelfConnect{ConnectURL: s.cfg.ConnectURL, SigningKeySHA256: hex.EncodeToString(digest[:])}, Passkeys: r.Observe.Passkeys}
	if r.ExtensionID != "" {
		cfg.Extensions = []contract.ExtensionRef{{ID: r.ExtensionID, ArchiveURL: s.cfg.InternalURL + "/internal/v1/sessions/" + r.ID + "/extensions/" + r.ExtensionID}}
	}
	if err := s.stateLaunch(ctx, r, &cfg); err != nil {
		return runtime.Launch{}, err
	}
	stealthLaunch(r, &cfg, s.cfg.StealthGeoURL)
	l := runtime.Launch{SessionID: r.ID, Token: s.signer.AgentToken(r.ID), ControlURL: s.cfg.InternalURL, Config: cfg, KeepAlive: r.KeepAlive}
	if r.FunctionBridge {
		l.Config.FunctionSocket = contract.FunctionSocketPath
		l.FunctionVolume = "openbase-fn-" + r.ID
	}
	return l, nil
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
		if !ready {
			// A start that ended without running frees its start slot.
			s.startEnded()
		}
		l.markEnded()
	}()
	try := s.firstStart(r)
	if fresh {
		var ok bool
		if i, ok = s.begin(l, r, track, &try); !ok {
			return
		}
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
		if r.Audio {
			needs = append(needs, contract.AgentCapabilityAudio)
		}
		if r.Camera {
			needs = append(needs, contract.AgentCapabilityCamera)
		}
		if needsSafeMinimum(r) {
			needs = append(needs, contract.AgentCapabilitySafeMinimum)
		}
		if r.Observe.Passkeys {
			needs = append(needs, contract.AgentCapabilityPasskeys)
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
		l.inspect, l.oom = false, false
		s.mu.Unlock()
		if oom {
			// The kernel killed a process in the sandbox for memory: most
			// often one tab's renderer, which Chromium survives (the tab
			// reloads on its next call). The session ends only if the
			// sandbox stopped, so look now.
			s.logger.Info("a process in the session's sandbox ran out of memory", "session_id", r.ID)
			inspect = true
		}
		switch {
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
				if !state.Running {
					end := exit(state)
					if r.Status != store.Pending || !retryable(end) {
						s.finish(l, i.ID, end)
						return
					}
					// The sandbox exited while starting: a busy host can
					// fail Chromium's start, so a fresh sandbox may succeed.
					var ok bool
					if i, ok = s.restart(l, r, track, &try, i.ID, end); !ok {
						return
					}
					nextInspect = time.Now()
					continue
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
			if !try.deadline.After(now) {
				var ok bool
				if i, ok = s.restart(l, r, track, &try, i.ID, ending{store.Failed, contract.FailureBrowserStart, "agent health check timed out", nil}); !ok {
					return
				}
				nextInspect = time.Now()
				continue
			}
			// The agent holds ?wait=1 open until Chromium is ready (up to 1 s), so
			// readiness is pushed instead of found by the next poll. Release
			// cancels the wait through cancelStart; other wakes (OOM, inspect,
			// disconnect) are handled when the wait returns, within the hold.
			poll, cancel := context.WithDeadline(l.ctx, try.deadline)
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
			next = minTime(next, minTime(nextHealthAsk(asked, time.Now()), try.deadline))
		}
		if r.Status == store.Running && !ready {
			close(l.ready)
			ready = true
			track.Ready()
			s.startEnded()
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

// starts counts a create's sandbox attempts and holds the current one's
// timeout and deadline.
type starts struct {
	n        int
	timeout  time.Duration
	deadline time.Time
	// retry is false for sessions whose start cannot be repeated: a fork
	// (its seed is handed over once) or a function's session (its volume is
	// shared with a job).
	retry bool
}

// firstStart is a session's first start attempt. Its deadline counts from
// admission, so a session adopted from another replica keeps the time it
// already had.
func (s *Service) firstStart(r store.Session) starts {
	t := s.startTimeout()
	_, fork := s.fork.starts.Load(r.ID)
	_, seeded := s.fork.seeds.Load(r.ID)
	return starts{n: 1, timeout: t, deadline: r.CreatedAt.Add(t), retry: !fork && !seeded && !r.FunctionBridge}
}

// retryable reports whether a start that ended so may succeed in a fresh
// sandbox: it timed out or its sandbox exited, which a busy host explains.
// Memory limits, lost sandboxes and refused settings fail the same way again.
func retryable(e ending) bool {
	return e.reason == contract.FailureBrowserStart || e.reason == contract.FailureRuntime
}

// startBackoff is the pause before start attempt n+1.
var startBackoff = func(n int) time.Duration { return min(time.Duration(n)*2*time.Second, 10*time.Second) }

// begin starts the session's sandbox. A start that misses its deadline, or
// whose sandbox exits while starting, is tried again in a fresh sandbox, up
// to OPENBASE_SESSION_START_ATTEMPTS in all. ok is false once the session
// has ended or this replica stopped running it.
func (s *Service) begin(l *live, r store.Session, track *telemetry.Lifecycle, try *starts) (runtime.Instance, bool) {
	for {
		start, cancel := context.WithDeadline(l.ctx, try.deadline)
		start = track.StartSandbox(start)
		s.mu.Lock()
		l.cancelStart = cancel
		if l.release {
			cancel()
		}
		s.mu.Unlock()
		spec, err := s.launch(start, r, try.timeout)
		i := runtime.Instance{}
		if err == nil {
			var path string
			i, path, err = s.startSandbox(start, r, spec)
			s.recordStartPath(r.ID, path)
		}
		track.SandboxStarted(err)
		s.mu.Lock()
		l.cancelStart = nil
		released := l.release
		s.mu.Unlock()
		cancel()
		if l.ctx.Err() != nil {
			return i, false
		}
		if released {
			s.finish(l, i.ID, ending{status: store.Completed})
			return i, false
		}
		if end := (capacityEnd{}); errors.As(err, &end) {
			// No start slot, or no memory, within startWait: the create is
			// refused for capacity, and it is not retried.
			s.finish(l, i.ID, ending{store.Failed, contract.FailureCapacity, end.Error(), nil})
			return i, false
		}
		if err != nil && errors.Is(err, runtime.ErrUnsupported) {
			// The runtime cannot enforce a setting: the create is refused
			// with the reason, and nothing was started. The row keeps the
			// reason, so a replayed create gets the same refusal.
			s.finish(l, i.ID, ending{store.Failed, contract.FailureUnsupported, err.Error(), nil})
			return i, false
		}
		if err == nil {
			s.mu.Lock()
			l.sandbox = i.ID
			s.mu.Unlock()
			return i, true
		}
		s.logger.Warn("session sandbox did not start", "session_id", r.ID, "attempt", try.n, "error", err.Error())
		end := ending{store.Failed, contract.FailureBrowserStart, startDetail(err), nil}
		again := errors.Is(err, context.DeadlineExceeded)
		if i.ID != "" {
			state, e := s.inspect(i.ID)
			if e == nil && !state.Running && (state.OOMKilled || state.ExitCode != 0) {
				end = exit(state)
				again = retryable(end)
			}
		}
		if !again {
			s.finish(l, i.ID, end)
			return i, false
		}
		if !s.retryStart(l, r, i.ID, try, end) {
			return i, false
		}
	}
}

// restart replaces a sandbox that failed to become ready with end by a fresh
// one, while attempts remain; otherwise it ends the session with end.
func (s *Service) restart(l *live, r store.Session, track *telemetry.Lifecycle, try *starts, sandbox string, end ending) (runtime.Instance, bool) {
	if !s.retryStart(l, r, sandbox, try, end) {
		return runtime.Instance{}, false
	}
	return s.begin(l, r, track, try)
}

// retryStart closes a start attempt that failed with end. While attempts
// remain it removes the sandbox, pauses and readies the next attempt with a
// new deadline; otherwise it ends the session. It reports whether to try
// again.
func (s *Service) retryStart(l *live, r store.Session, sandbox string, try *starts, end ending) bool {
	if !try.retry || try.n >= s.cfg.Starts.Attempts {
		if try.n > 1 {
			end.detail += fmt.Sprintf(" (after %d attempts)", try.n)
		}
		if sandbox == "" {
			// A start that timed out may have created a sandbox it never
			// reported.
			s.discard(r.ID, "")
		}
		s.finish(l, sandbox, end)
		return false
	}
	s.logger.Warn("session sandbox did not become ready; starting a fresh one", "session_id", r.ID, "attempt", try.n, "reason", end.detail)
	s.discard(r.ID, sandbox)
	s.mu.Lock()
	l.sandbox, l.oom, l.inspect = "", false, false
	s.mu.Unlock()
	wait := time.NewTimer(startBackoff(try.n))
	defer wait.Stop()
	for {
		select {
		case <-l.ctx.Done():
			return false
		case <-wait.C:
			try.n++
			try.timeout = s.retryTimeout(try.timeout)
			try.deadline = time.Now().Add(try.timeout)
			return true
		case <-l.wake:
		}
		s.mu.Lock()
		released := l.release
		s.mu.Unlock()
		if released {
			s.finish(l, "", ending{status: store.Completed})
			return false
		}
	}
}

// retryTimeout is the time the next start attempt gets after one that had
// last. A missed start says this host starts sandboxes slower than the
// timeout assumes, and the host load the timeout follows can miss that (a
// busy Docker daemon or disk, or a burst of starts the one-minute load
// average has not caught yet). A retry with the same time would miss the
// same way, so it gets twice as long, up to OPENBASE_SESSION_START_TIMEOUT_MAX.
func (s *Service) retryTimeout(last time.Duration) time.Duration {
	return max(s.startTimeout(), min(2*last, s.cfg.StartTimeoutLimit()))
}

// discard removes a failed attempt's sandbox and any other the runtime still
// has for the session (a start that timed out may have created one it never
// reported), so the next attempt starts clean.
func (s *Service) discard(id, sandbox string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 15*time.Second)
	defer cancel()
	var ids []string
	if sandbox != "" {
		ids = append(ids, sandbox)
	}
	if list, err := s.rt.List(ctx); err == nil {
		for _, i := range list {
			if i.SessionID == id && i.ID != sandbox {
				ids = append(ids, i.ID)
			}
		}
	}
	for _, c := range ids {
		if err := s.rt.Remove(ctx, c); err != nil && !errors.Is(err, contract.ErrNotFound) {
			s.logger.Warn("could not remove a failed start's sandbox", "session_id", id, "error", err.Error())
		}
	}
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
