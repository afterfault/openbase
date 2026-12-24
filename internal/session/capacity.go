// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

// cpuOvercommit is how many sessions share each CPU of their per-session
// CPU limit: a browser mostly waits on the page or the agent.
const cpuOvercommit = 4

// minMemoryFloor is the least available memory the auto floor keeps.
const minMemoryFloor = 512 << 20

// defaultWorkingSet is OPENBASE_SESSION_WORKING_SET's default: about what a
// session on a heavy page uses.
const defaultWorkingSet = 768 << 20

// Bounds name the rule that set a host's session capacity.
const (
	BoundMemory   = "memory"
	BoundCPU      = "cpu"
	BoundNetworks = "networks"
)

// HostLimits is what one session takes of a session host, for HostCapacity.
type HostLimits struct {
	// Memory is what a session is counted at: its per-session limit, or
	// the working set a session is expected to use.
	Memory   int64
	NanoCPUs int64
	// Networks is how many sandboxes can get a network of their own;
	// negative is no such bound.
	Networks int
}

// Capacity is the default admission for one session host. Bound is the
// rule that set Sessions: BoundMemory, BoundCPU or BoundNetworks.
type Capacity struct {
	Sessions, Starting int
	Bound              string
}

// HostCapacity is the default admission for one session host: as many
// sessions as fit in 90% of its memory at l.Memory each, in its CPUs at
// l.NanoCPUs each shared cpuOvercommit ways, and in l.Networks, whichever is
// fewest (at least 1); and as many starting at once as half its CPUs (a
// Chromium start keeps about one CPU busy), at least 2.
func HostCapacity(h runtime.Host, l HostLimits) Capacity {
	cpus := max(h.CPUs, 1)
	memory, nanoCPUs := l.Memory, l.NanoCPUs
	if memory <= 0 {
		memory = 2 << 30
	}
	if nanoCPUs <= 0 {
		nanoCPUs = 1e9
	}
	c := Capacity{Sessions: int(h.Memory / 10 * 9 / memory), Bound: BoundMemory}
	if n := int(int64(cpus) * cpuOvercommit * 1e9 / nanoCPUs); n < c.Sessions {
		c.Sessions, c.Bound = n, BoundCPU
	}
	if l.Networks >= 0 && l.Networks < c.Sessions {
		c.Sessions, c.Bound = l.Networks, BoundNetworks
	}
	c.Sessions = max(c.Sessions, 1)
	c.Starting = min(max(cpus/2, 2), c.Sessions)
	return c
}

// meminfo reads the memory of the machine the control plane runs on.
var meminfo = func() ([]byte, error) { return os.ReadFile("/proc/meminfo") }

// hostMemory is this machine's total and available memory in bytes.
func hostMemory() (total, available int64, err error) {
	b, err := meminfo()
	if err != nil {
		return 0, 0, err
	}
	total, available = -1, -1
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		key, rest, ok := bytes.Cut(sc.Bytes(), []byte(":"))
		if !ok {
			continue
		}
		f := bytes.Fields(rest)
		if len(f) != 2 || string(f[1]) != "kB" {
			continue
		}
		kb, err := strconv.ParseInt(string(f[0]), 10, 64)
		if err != nil || kb < 0 || kb > 1<<53 {
			continue
		}
		switch string(key) {
		case "MemTotal":
			total = kb << 10
		case "MemAvailable":
			available = kb << 10
		}
	}
	if total <= 0 || available < 0 {
		return 0, 0, errors.New("/proc/meminfo has no MemTotal or MemAvailable")
	}
	return total, available, nil
}

// resolveCapacity sets the admission caps left to auto from the session
// host. With the Docker runtime, MaxSessions=auto counts each session at
// its expected working set when this process can watch the session host's
// available memory (it runs on that host), and then guards it with
// memoryFloor; otherwise, and with any other runtime, at its memory limit.
// A runtime with no single host (Kubernetes) gets no cap unless one is
// configured.
func (s *Service) resolveCapacity(ctx context.Context) {
	if s.cfg.MaxSessions != config.CapacityAuto && s.cfg.MaxStarting != config.CapacityAuto {
		return
	}
	var c Capacity
	attrs := []any{}
	if hr, ok := s.rt.(runtime.HostReporter); ok {
		hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		h, err := hr.Host(hctx)
		cancel()
		if err == nil && h.Memory > 0 {
			l := HostLimits{Memory: s.cfg.Memory, NanoCPUs: s.cfg.NanoCPUs, Networks: -1}
			if s.cfg.MaxSessions == config.CapacityAuto && s.cfg.Runtime == config.RuntimeDocker {
				if why := s.watchMemory(h); why == "" {
					// Never more than the limit, which no session exceeds.
					l.Memory = cmp.Or(s.cfg.SessionWorkingSet, defaultWorkingSet)
					if s.cfg.Memory > 0 {
						l.Memory = min(l.Memory, s.cfg.Memory)
					}
					s.workingSet = l.Memory
					attrs = append(attrs, "per_session_mib", l.Memory>>20, "memory_floor_mib", s.memoryFloor>>20)
				} else {
					s.logger.Info("the session host's available memory cannot be read here ("+why+"); OPENBASE_MAX_SESSIONS=auto counts each session at OPENBASE_SESSION_MEMORY, with no memory guard", "per_session_mib", l.Memory>>20)
				}
			}
			l.Networks, attrs = s.networkBound(ctx, attrs)
			c = HostCapacity(h, l)
			attrs = append(attrs, "bound", c.Bound)
		} else {
			s.logger.Warn("session host not described; set OPENBASE_MAX_SESSIONS and OPENBASE_MAX_STARTING", "error", errText(err))
		}
	} else {
		s.logger.Info("the session runtime has no single host; set OPENBASE_MAX_SESSIONS and OPENBASE_MAX_STARTING to cap admission")
	}
	if s.cfg.MaxSessions == config.CapacityAuto {
		s.cfg.MaxSessions = c.Sessions
	}
	if s.cfg.MaxStarting == config.CapacityAuto {
		s.cfg.MaxStarting = c.Starting
		if s.cfg.MaxSessions > 0 && c.Starting > s.cfg.MaxSessions {
			s.cfg.MaxStarting = s.cfg.MaxSessions
		}
	}
	s.logger.Info("session admission", append([]any{"max_sessions", s.cfg.MaxSessions, "max_starting", s.cfg.MaxStarting}, attrs...)...)
}

// watchMemory turns on the memory guard when this process reads the
// session host's memory: the Docker daemon is on a local socket, and this
// machine's total is the one the daemon reports. It returns why not, or "".
func (s *Service) watchMemory(h runtime.Host) string {
	if !strings.HasPrefix(h.Daemon, "unix://") {
		return "the Docker daemon is not on a local socket"
	}
	total, _, err := hostMemory()
	switch {
	case err != nil:
		return err.Error()
	case total != h.Memory:
		return "the control plane does not run on the session host"
	}
	s.memoryFloor = s.cfg.HostMemoryFloor
	if s.memoryFloor == config.CapacityAuto {
		s.memoryFloor = max(h.Memory/10, minMemoryFloor)
	}
	return ""
}

// networkBound is how many sessions can get a network of their own once
// the warm pools have theirs: each pool keeps one per browser of its size.
// A pool grows past its size only into networks still free (reconcile), and
// a claim hands its browser's network to the session. Negative: no such
// bound.
func (s *Service) networkBound(ctx context.Context, attrs []any) (int, []any) {
	nr, ok := s.rt.(runtime.NetworkReporter)
	if !ok {
		return -1, attrs
	}
	nctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	n, err := nr.SessionNetworks(nctx)
	cancel()
	if err != nil {
		s.logger.Warn("session networks not counted; OPENBASE_MAX_SESSIONS=auto is not bounded by them", "error", err.Error())
		return -1, attrs
	}
	if n.Free < 0 {
		return -1, attrs
	}
	warm := 0
	if s.pools.enabled() {
		for _, p := range s.cfg.Warm.Pools {
			warm += p.Size
		}
	}
	attrs = append(attrs, "session_networks", n.Free, "warm_networks", warm)
	if n.Assumed {
		attrs = append(attrs, "address_pools", "not reported by the Docker daemon; assumed Docker's defaults (31 networks)")
	}
	return max(n.Free-warm, 0), attrs
}

// memoryGuard is the session host's memory for admission (store.MemoryGuard);
// no guard without a floor, or when the read fails (the host was readable at
// start).
func (s *Service) memoryGuard() store.MemoryGuard {
	if s.memoryFloor <= 0 {
		return store.MemoryGuard{}
	}
	_, available, err := hostMemory()
	if err != nil {
		return store.MemoryGuard{}
	}
	return store.MemoryGuard{Available: available, Floor: s.memoryFloor, WorkingSet: s.workingSet}
}

// hostMemoryLow reports whether the session host's available memory is
// under the floor: no cold start begins until it recovers (startSlot). A
// failed read (the host was readable at start) does not refuse.
func (s *Service) hostMemoryLow() bool {
	if s.memoryFloor <= 0 {
		return false
	}
	_, available, err := hostMemory()
	return err == nil && available < s.memoryFloor
}

func errText(err error) string {
	if err == nil {
		return "the host reported no memory"
	}
	return err.Error()
}
