// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/config"
)

// loadavg is the file the host's load average is read from; tests replace it.
var loadavg = "/proc/loadavg"

// hostLoad is the host's one-minute load average per CPU, or 0 where it
// cannot be read. Docker sandboxes run on the control plane's host (or its
// Docker daemon's), so a busy host is one where they start slowly.
func hostLoad() float64 {
	b, err := os.ReadFile(loadavg)
	if err != nil {
		return 0
	}
	first, _, _ := strings.Cut(string(b), " ")
	load, err := strconv.ParseFloat(first, 64)
	if err != nil || load < 0 {
		return 0
	}
	return load / float64(runtime.NumCPU())
}

// startTimeout is how long the next sandbox may take to become ready. With
// the Docker runtime it grows with the host's load; other runtimes start
// sandboxes on machines whose load this host cannot see.
func (s *Service) startTimeout() time.Duration {
	if s.cfg.Runtime != config.RuntimeDocker {
		return s.cfg.StartTimeout
	}
	return s.cfg.StartTimeoutUnder(hostLoad())
}
