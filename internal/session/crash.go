// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"fmt"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// crashReport makes sure a session that ended abnormally (out of memory,
// Chromium crashed, sandbox lost or exited) has a crash report, and returns
// its id. When the agent already reported Chromium's exit, that report is
// completed with how the session ended; otherwise the control plane writes a
// sandbox report from what the runtime saw. Reports never hold page content,
// URLs, cookies or CDP parameters.
func (s *Service) crashReport(id string, end ending) string {
	switch end.reason {
	case contract.FailureOOM, contract.FailureBrowserCrashed, contract.FailureLost, contract.FailureRuntime:
	default:
		return ""
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 3*time.Second)
	defer cancel()
	r, err := s.db.Lookup(ctx, id)
	if err != nil {
		return ""
	}
	oom := end.reason == contract.FailureOOM
	prior, err := s.db.SessionCrash(ctx, id)
	if err == nil && prior.Kind == "browser" {
		prior.OOM = prior.OOM || oom
		prior.Ending = string(end.reason)
		if err := s.db.UpdateCrashReport(ctx, prior); err != nil {
			s.logger.Warn("crash report update failed", "session_id", id, "error", err)
		}
		return prior.ID
	}
	c := store.CrashReport{Image: s.cfg.BrowserImage, Ending: string(end.reason)}
	c.Kind, c.Status, c.OOM, c.At = "sandbox", string(end.reason), oom, time.Now().UTC()
	c.MemoryLimitBytes = s.cfg.Memory
	if end.code != nil {
		code := *end.code
		c.ExitCode = &code
		if code > 128 && code < 160 {
			c.Signal = signalName(code - 128)
		}
	}
	if r.RunningAt != nil {
		c.UptimeMS = time.Since(*r.RunningAt).Milliseconds()
	}
	// The journal holds whatever a client sent as "method": keep only
	// method names, as agent reports do.
	c.LastMethods = []string{}
	if recent, err := s.db.RecentMethods(ctx, id, 50); err == nil {
		c.LastMethods = methodNames(recent)
	}
	if prior.ID != "" {
		// A renderer crashed earlier in this session: keep what only the
		// agent knew.
		c.BrowserVersion = prior.BrowserVersion
		if len(c.LastMethods) == 0 {
			c.LastMethods = prior.LastMethods
		}
	}
	added, err := s.db.AddCrashReport(ctx, r.ProjectID, id, c, s.cfg.CrashReportsKeep)
	if err != nil {
		s.logger.Warn("crash report not stored", "session_id", id, "error", err)
		return ""
	}
	return added.ID
}

// methodNames keeps the journal entries that are CDP method names; anything
// else a client sent as "method" (URLs, tokens, text) is dropped.
func methodNames(recent []string) []string {
	out := []string{}
	for _, m := range recent {
		if contract.CDPMethodName.MatchString(m) {
			out = append(out, m)
		}
	}
	return out
}

func signalName(n int) string {
	switch n {
	case 4:
		return "SIGILL"
	case 5:
		return "SIGTRAP"
	case 6:
		return "SIGABRT"
	case 7:
		return "SIGBUS"
	case 9:
		return "SIGKILL"
	case 11:
		return "SIGSEGV"
	case 15:
		return "SIGTERM"
	}
	return fmt.Sprintf("signal %d", n)
}
