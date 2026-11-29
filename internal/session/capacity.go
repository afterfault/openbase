// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/runtime"
)

// cpuOvercommit is how many sessions share each CPU of their per-session
// CPU limit: a browser mostly waits on the page or the agent.
const cpuOvercommit = 4

// HostCapacity is the default admission for one session host: as many
// sessions as fit in 90% of its memory at memory bytes each and in its CPUs
// at nanoCPUs each, shared cpuOvercommit ways, and as many starting at once
// as half its CPUs (a Chromium start keeps about one CPU busy), at least 2.
func HostCapacity(h runtime.Host, memory, nanoCPUs int64) (sessions, starting int) {
	cpus := max(h.CPUs, 1)
	if memory <= 0 {
		memory = 2 << 30
	}
	if nanoCPUs <= 0 {
		nanoCPUs = 1e9
	}
	sessions = int(h.Memory / 10 * 9 / memory)
	sessions = min(sessions, int(int64(cpus)*cpuOvercommit*1e9/nanoCPUs))
	sessions = max(sessions, 1)
	starting = min(max(cpus/2, 2), sessions)
	return sessions, starting
}

// resolveCapacity sets the admission caps left to auto from the session
// host. A runtime with no single host (Kubernetes) gets no cap unless one is
// configured.
func (s *Service) resolveCapacity(ctx context.Context) {
	if s.cfg.MaxSessions != config.CapacityAuto && s.cfg.MaxStarting != config.CapacityAuto {
		return
	}
	sessions, starting := 0, 0
	if hr, ok := s.rt.(runtime.HostReporter); ok {
		hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		h, err := hr.Host(hctx)
		cancel()
		if err == nil && h.Memory > 0 {
			sessions, starting = HostCapacity(h, s.cfg.Memory, s.cfg.NanoCPUs)
		} else {
			s.logger.Warn("session host not described; set OPENBASE_MAX_SESSIONS and OPENBASE_MAX_STARTING", "error", errText(err))
		}
	} else {
		s.logger.Info("the session runtime has no single host; set OPENBASE_MAX_SESSIONS and OPENBASE_MAX_STARTING to cap admission")
	}
	if s.cfg.MaxSessions == config.CapacityAuto {
		s.cfg.MaxSessions = sessions
	}
	if s.cfg.MaxStarting == config.CapacityAuto {
		s.cfg.MaxStarting = starting
		if s.cfg.MaxSessions > 0 && starting > s.cfg.MaxSessions {
			s.cfg.MaxStarting = s.cfg.MaxSessions
		}
	}
	s.logger.Info("session admission", "max_sessions", s.cfg.MaxSessions, "max_starting", s.cfg.MaxStarting)
}

func errText(err error) string {
	if err == nil {
		return "the host reported no memory"
	}
	return err.Error()
}
