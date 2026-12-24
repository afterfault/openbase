// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// Sessions made with session_create end after a stretch with no tool call
// rather than at a fixed time.
const (
	defaultIdleWindow = 30 * 60 // seconds without a tool call before the session ends
	sandboxSleepSec   = 120     // Docker sandboxes freeze after this long with no CDP traffic
	endWarning        = 60 * time.Second
)

// Idle windows sessions accept, in seconds.
const (
	minIdleWindow = 60
	maxIdleWindow = 21600
)

// clampWindow brings an idle window into the range sessions accept; note says
// what changed, "" when nothing did.
func clampWindow(sec int, field string) (int, string) {
	switch {
	case sec < minIdleWindow:
		return minIdleWindow, fmt.Sprintf("%s %d is below the minimum, so it is %d", field, sec, minIdleWindow)
	case sec > maxIdleWindow:
		return maxIdleWindow, fmt.Sprintf("%s %d is above the maximum, so it is %d", field, sec, maxIdleWindow)
	}
	return sec, ""
}

// endedError says which session a call needed, when and why it ended, and
// how to carry on.
type endedError struct{ msg string }

func (e *endedError) Error() string {
	if e.msg == "" {
		return "the session is no longer running; create a new one with session_create"
	}
	return e.msg
}

// ended describes a session that is no longer running.
func (k *call) ended(ctx context.Context, r store.Session) error {
	if r.Status == store.Pending {
		return &endedError{fmt.Sprintf("session %s is still starting; retry in a few seconds (session_info shows its status)", r.ID)}
	}
	when := r.UpdatedAt
	if r.EndedAt != nil {
		when = *r.EndedAt
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "session %s ended at %s (%s); it is %s, not RUNNING", r.ID, when.UTC().Format(time.RFC3339), endReason(r, when), r.Status)
	if u := k.s.lastURL(ctx, r.ID); u != "" {
		sb.WriteString("; last URL " + u)
	}
	if k.s.d.DB != nil {
		if list, err := k.s.d.DB.CrashReports(ctx, k.project.ID, r.ID, 1); err == nil && len(list) > 0 {
			c := list[0]
			how := c.Status
			if c.Signal != "" {
				how += " " + c.Signal
			} else if c.ExitCode != nil {
				how += fmt.Sprintf(" exit %d", *c.ExitCode)
			}
			fmt.Fprintf(&sb, "\ncrash report %s: %s (%s), out of memory: %t", c.ID, c.Kind, strings.TrimSpace(how), c.OOM)
			if c.MemoryLimitBytes > 0 {
				fmt.Fprintf(&sb, ", memory %d of %d MiB", c.MemoryBytes>>20, c.MemoryLimitBytes>>20)
			}
		}
	}
	k.c.mu.Lock()
	urls := k.c.tabs[r.ID]
	k.c.mu.Unlock()
	if len(urls) > 0 {
		fmt.Fprintf(&sb, "\nits open tabs were: %s\nnavigate to one (without sessionId) to start a new session, or create one with session_create and open them again", strings.Join(urls, " "))
	} else {
		sb.WriteString("\nnavigate (without sessionId) starts a new session, or create one with session_create")
	}
	if r.ContextID != "" {
		fmt.Fprintf(&sb, " (contextId %s keeps its logins)", r.ContextID)
	}
	return &endedError{sb.String()}
}

// endReason says why a session ended, in words.
func endReason(r store.Session, when time.Time) string {
	timedOut := r.Status == store.TimedOut || (r.Status == store.Completed && !r.ReleaseRequested && !when.Before(r.ExpiresAt.Add(-time.Second)))
	switch {
	case timedOut && r.ActivityTimeoutSec > 0:
		return fmt.Sprintf("idle timeout %d s", r.ActivityTimeoutSec)
	case timedOut:
		return fmt.Sprintf("timeout %d s", int(r.ExpiresAt.Sub(r.CreatedAt).Round(time.Second)/time.Second))
	case r.Status == store.Failed && r.FailureReason != "" && r.FailureDetail != "":
		return "failed: " + string(r.FailureReason) + " (" + r.FailureDetail + ")"
	case r.Status == store.Failed && r.FailureReason != "":
		return "failed: " + string(r.FailureReason)
	case r.Status == store.Failed && r.FailureDetail != "":
		return "failed: " + r.FailureDetail
	case r.Status == store.Failed:
		return "failed"
	case r.ReleaseRequested, r.Status == store.Completed:
		// A completed session that did not time out was released.
		return "released"
	}
	return strings.ToLower(r.Status)
}

// noteURL remembers the page a session was last on, for the message a call
// gets once the session has ended.
func (s *Server) noteURL(id string) {
	b := s.driver.Peek(id)
	if b == nil {
		return
	}
	tabs, active := b.Tabs()
	for _, t := range tabs {
		if t.ID == active && t.URL != "" {
			s.mu.Lock()
			if s.urls == nil {
				s.urls = map[string]string{}
			}
			s.urls[id] = t.URL
			s.mu.Unlock()
		}
	}
}

// lastURL is the page a session was last seen on: the one noted by this
// server, else the last page of its replay.
func (s *Server) lastURL(ctx context.Context, id string) string {
	s.mu.Lock()
	u := s.urls[id]
	s.mu.Unlock()
	if u != "" {
		return u
	}
	if pages, err := s.d.DB.ReplayPages(ctx, id); err == nil && len(pages) > 0 {
		return pages[len(pages)-1].URL
	}
	return ""
}

// endedCall turns a call that failed because its session is gone into the
// ended message for that session.
func (s *Server) endedCall(ctx context.Context, k *call, err error) error {
	var e *endedError
	if k.session == "" || errors.As(err, &e) || (!errors.Is(err, contract.ErrNotRunning) && !errors.Is(err, browser.ErrClosed)) {
		return err
	}
	r, gerr := s.d.DB.Get(ctx, k.project.ID, k.session)
	if gerr != nil || r.Status == store.Running {
		return err
	}
	return k.ended(ctx, r)
}

// touch extends the session a call used when the call did not go through
// sessionID (session_info, for one): every tool call counts as activity.
func (k *call) touch(ctx context.Context) {
	if k.kept || k.session == "" {
		return
	}
	r, err := k.s.d.DB.Get(ctx, k.project.ID, k.session)
	if err != nil || r.Status != store.Running {
		return
	}
	_, _ = k.keep(ctx, r)
}

// hold keeps a session alive while a long call runs: wait_for and
// wait_for_human can last longer than the idle window, and the whole call
// is activity. The returned func stops it.
func (k *call) hold(ctx context.Context, id string) (stop func()) {
	if id == "" || k.s.local != nil {
		// A local session has no idle timeout, and no store to extend it in.
		return func() {}
	}
	r, err := k.s.d.DB.Get(ctx, k.project.ID, id)
	if err != nil || r.ActivityTimeoutSec <= 0 {
		return func() {}
	}
	return holdEvery(ctx, holdInterval(r.ActivityTimeoutSec), func(ctx context.Context) {
		_, _ = k.s.d.DB.ExtendSession(ctx, k.project.ID, id, r.ActivityTimeoutSec, false)
	})
}

// holdInterval is how often hold extends a session with an idle window of
// window seconds: three times per window, at least every 30 s.
func holdInterval(window int) time.Duration {
	return min(time.Duration(window)*time.Second/3, 30*time.Second)
}

// holdEvery calls extend every interval until the returned func is called.
func holdEvery(ctx context.Context, every time.Duration, extend func(context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				extend(ctx)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// keep moves a session's end forward when it ends on inactivity, wakes a
// sandbox that fell asleep, and notes a warning when the end is near.
func (k *call) keep(ctx context.Context, r store.Session) (store.Session, error) {
	k.kept = true
	if r.ActivityTimeoutSec > 0 {
		end, err := k.s.d.DB.ExtendSession(ctx, k.project.ID, r.ID, r.ActivityTimeoutSec, false)
		if errors.Is(err, contract.ErrNotRunning) {
			if cur, gerr := k.s.d.DB.Get(ctx, k.project.ID, r.ID); gerr == nil {
				return cur, k.ended(ctx, cur)
			}
		}
		if err != nil {
			return r, err
		}
		r.ExpiresAt = end
	}
	if r.PausedAt != nil && k.s.d.Sessions != nil {
		k.s.d.Sessions.WakeSession(r.ID)
		for i := 0; i < 60 && r.PausedAt != nil; i++ {
			select {
			case <-ctx.Done():
				return r, ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
			cur, err := k.s.d.DB.Get(ctx, k.project.ID, r.ID)
			if err != nil {
				return r, err
			}
			r.PausedAt = cur.PausedAt
		}
	}
	if left := time.Until(r.ExpiresAt); left < endWarning {
		k.warn = fmt.Sprintf("warning: session %s ends in %d s (at %s); call session_extend to keep it", r.ID, max(int(left/time.Second), 0), r.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return r, nil
}

// idleSleep reports whether the runtime can freeze an idle sandbox.
func idleSleep(cfg config.Config) bool { return cfg.Runtime == config.RuntimeDocker }
