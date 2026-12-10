// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/runtime"
)

func TestHostCapacity(t *testing.T) {
	const gib, mib = 1 << 30, 1 << 20
	// What the kernel of an 8 vCPU / 8 GiB machine reports as its total.
	const small = 8342253568
	for _, c := range []struct {
		name                     string
		host                     runtime.Host
		limits                   HostLimits
		wantSessions, wantStarts int
		wantBound                string
	}{
		{"memory bound", runtime.Host{CPUs: 8, Memory: 62 * gib}, HostLimits{Memory: 4 * gib, NanoCPUs: 2e9, Networks: -1}, 13, 4, BoundMemory},
		{"cpu bound", runtime.Host{CPUs: 8, Memory: 62 * gib}, HostLimits{Memory: 2 * gib, NanoCPUs: 2e9, Networks: -1}, 16, 4, BoundCPU},
		{"small host", runtime.Host{CPUs: 2, Memory: 4 * gib}, HostLimits{Memory: 2 * gib, NanoCPUs: 2e9, Networks: -1}, 1, 1, BoundMemory},
		{"one cpu", runtime.Host{CPUs: 1, Memory: 16 * gib}, HostLimits{Memory: 1 * gib, NanoCPUs: 1e9, Networks: -1}, 4, 2, BoundCPU},
		{"unset limits", runtime.Host{CPUs: 4, Memory: 64 * gib}, HostLimits{Networks: -1}, 16, 2, BoundCPU},
		// The limit counts 3 sessions on 8 GiB; the default working set 9:
		// 0.9 × 7.77 GiB / 768 MiB = 9.32, rounded down.
		{"8 GiB at the limit", runtime.Host{CPUs: 8, Memory: small}, HostLimits{Memory: 2 * gib, NanoCPUs: 2e9, Networks: -1}, 3, 3, BoundMemory},
		{"8 GiB at the working set", runtime.Host{CPUs: 8, Memory: small}, HostLimits{Memory: 768 * mib, NanoCPUs: 2e9, Networks: -1}, 9, 4, BoundMemory},
		{"nominal 8 GiB", runtime.Host{CPUs: 8, Memory: 8 * gib}, HostLimits{Memory: 768 * mib, NanoCPUs: 2e9, Networks: -1}, 9, 4, BoundMemory},
		// 13.98 sessions round down to 13, not up to 14.
		{"rounded down", runtime.Host{CPUs: 8, Memory: small}, HostLimits{Memory: 512 * mib, NanoCPUs: 2e9, Networks: -1}, 13, 4, BoundMemory},
		{"16 GiB, cpu bound", runtime.Host{CPUs: 8, Memory: 16 * gib}, HostLimits{Memory: 768 * mib, NanoCPUs: 2e9, Networks: -1}, 16, 4, BoundCPU},
		{"64 GiB, one cpu each", runtime.Host{CPUs: 16, Memory: 64 * gib}, HostLimits{Memory: 768 * mib, NanoCPUs: 1e9, Networks: -1}, 64, 8, BoundCPU},
		{"2 GiB host", runtime.Host{CPUs: 2, Memory: 2 * gib}, HostLimits{Memory: 768 * mib, NanoCPUs: 2e9, Networks: -1}, 2, 2, BoundMemory},
		{"networks bound", runtime.Host{CPUs: 8, Memory: small}, HostLimits{Memory: 768 * mib, NanoCPUs: 2e9, Networks: 7}, 7, 4, BoundNetworks},
		{"networks above memory", runtime.Host{CPUs: 8, Memory: small}, HostLimits{Memory: 768 * mib, NanoCPUs: 2e9, Networks: 27}, 9, 4, BoundMemory},
		{"no network left", runtime.Host{CPUs: 8, Memory: small}, HostLimits{Memory: 768 * mib, NanoCPUs: 2e9, Networks: 0}, 1, 1, BoundNetworks},
	} {
		got := HostCapacity(c.host, c.limits)
		if got.Sessions != c.wantSessions || got.Starting != c.wantStarts || got.Bound != c.wantBound {
			t.Errorf("%s: HostCapacity = %+v; want %d sessions, %d starting, bound by %s", c.name, got, c.wantSessions, c.wantStarts, c.wantBound)
		}
	}
}

func setMeminfo(t *testing.T, text string, err error) {
	t.Helper()
	prev := meminfo
	meminfo = func() ([]byte, error) { return []byte(text), err }
	t.Cleanup(func() { meminfo = prev })
}

func meminfoText(totalKB, availableKB int64) string {
	return fmt.Sprintf("MemTotal:       %d kB\nMemFree:         1000 kB\nMemAvailable:   %d kB\nBuffers:            0 kB\n", totalKB, availableKB)
}

// /proc/meminfo is read field by field; anything malformed is an error, not
// a number made up from the rest.
func TestHostMemory(t *testing.T) {
	setMeminfo(t, meminfoText(8146732, 7000000), nil)
	if total, avail, err := hostMemory(); err != nil || total != 8342253568 || avail != 7000000<<10 {
		t.Fatalf("hostMemory = %d, %d, %v", total, avail, err)
	}
	for _, bad := range []string{
		"",
		"MemTotal: 8146732 kB\n",
		"MemAvailable: 1 kB\n",
		"MemTotal: -8 kB\nMemAvailable: 1 kB\n",
		"MemTotal: 8146732 MB\nMemAvailable: 1 kB\n",
		"MemTotal: 99999999999999999999 kB\nMemAvailable: 1 kB\n",
		"MemTotal 8146732 kB\nMemAvailable 1 kB\n",
		"MemTotal: 0x10 kB\nMemAvailable: 1 kB\n",
		strings.Repeat("x", 1<<17),
	} {
		setMeminfo(t, bad, nil)
		if total, avail, err := hostMemory(); err == nil {
			t.Errorf("meminfo %.40q read as %d total, %d available", bad, total, avail)
		}
	}
	setMeminfo(t, "", errors.New("no /proc here"))
	if _, _, err := hostMemory(); err == nil {
		t.Error("a failed read is not an error")
	}
}

// hostRuntime describes one session host, and its session networks when
// networks is set.
type hostRuntime struct {
	runtime.Runtime
	host     runtime.Host
	networks *runtime.Networks
}

func (h hostRuntime) Host(context.Context) (runtime.Host, error) { return h.host, nil }

type networkedHost struct{ hostRuntime }

func (h networkedHost) SessionNetworks(context.Context) (runtime.Networks, error) {
	return *h.networks, nil
}

// localDaemon is how the Docker driver reports a daemon on this machine.
const localDaemon = "unix:///var/run/docker.sock"

func capacityService(t *testing.T, rt runtime.Runtime, cfg config.Config) (*Service, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	return &Service{cfg: cfg, rt: rt, logger: slog.New(slog.NewTextHandler(&logs, nil)), pools: &pools{}}, &logs
}

// MaxSessions=auto on the host it runs on: sized by the working set, guarded
// by the floor; on another host (a remote Docker daemon) or without
// /proc/meminfo: the limit, no guard, and one log line saying so. Explicit
// caps are kept as set, with no guard.
func TestResolveCapacity(t *testing.T) {
	const small = 8342253568
	host := runtime.Host{CPUs: 8, Memory: small, Daemon: localDaemon}
	auto := config.Config{Runtime: config.RuntimeDocker, MaxSessions: config.CapacityAuto, MaxStarting: config.CapacityAuto, Memory: 2 << 30, NanoCPUs: 2e9, SessionWorkingSet: 768 << 20, HostMemoryFloor: config.CapacityAuto}

	setMeminfo(t, meminfoText(small>>10, 7000000), nil)
	s, logs := capacityService(t, hostRuntime{host: host}, auto)
	s.resolveCapacity(t.Context())
	if s.cfg.MaxSessions != 9 || s.cfg.MaxStarting != 4 || s.memoryFloor != small/10 || s.workingSet != 768<<20 {
		t.Fatalf("local host: %d sessions, %d starting, floor %d, working set %d; want 9, 4, %d, 768 MiB", s.cfg.MaxSessions, s.cfg.MaxStarting, s.memoryFloor, s.workingSet, int64(small/10))
	}
	if !strings.Contains(logs.String(), "msg=\"session admission\" max_sessions=9 max_starting=4") || !strings.Contains(logs.String(), "bound=memory") {
		t.Errorf("admission log line: %s", logs.String())
	}

	// A small host keeps at least 512 MiB available; a set floor wins.
	setMeminfo(t, meminfoText(2<<20, 1<<20), nil)
	s, _ = capacityService(t, hostRuntime{host: runtime.Host{CPUs: 2, Memory: 2 << 30, Daemon: localDaemon}}, auto)
	if s.resolveCapacity(t.Context()); s.memoryFloor != 512<<20 {
		t.Errorf("2 GiB host floor %d, want 512 MiB", s.memoryFloor)
	}
	set := auto
	set.HostMemoryFloor = 3 << 30
	setMeminfo(t, meminfoText(small>>10, 7000000), nil)
	s, _ = capacityService(t, hostRuntime{host: host}, set)
	if s.resolveCapacity(t.Context()); s.memoryFloor != 3<<30 {
		t.Errorf("set floor %d, want 3 GiB", s.memoryFloor)
	}

	// The working set never counts a session above its limit.
	big := auto
	big.SessionWorkingSet, big.Memory = 4<<30, 1<<30
	s, _ = capacityService(t, hostRuntime{host: host}, big)
	if s.resolveCapacity(t.Context()); s.cfg.MaxSessions != 6 {
		t.Errorf("working set above the limit: %d sessions, want 6 (at the 1 GiB limit)", s.cfg.MaxSessions)
	}

	// A daemon reached over TCP or SSH may be a twin machine with the same
	// total: never sized by the working set, never guarded.
	for name, read := range map[string]func() string{
		"remote host":       func() string { setMeminfo(t, meminfoText(64<<20, 60<<20), nil); return localDaemon },
		"no meminfo":        func() string { setMeminfo(t, "", errors.New("open /proc/meminfo: no such file")); return localDaemon },
		"bad meminfo":       func() string { setMeminfo(t, "MemTotal: lots\n", nil); return localDaemon },
		"tcp, equal totals": func() string { setMeminfo(t, meminfoText(small>>10, 7000000), nil); return "tcp://10.0.0.2:2376" },
		"ssh, equal totals": func() string { setMeminfo(t, meminfoText(small>>10, 7000000), nil); return "ssh://ops@twin" },
		"no daemon address": func() string { setMeminfo(t, meminfoText(small>>10, 7000000), nil); return "" },
	} {
		h := host
		h.Daemon = read()
		s, logs := capacityService(t, hostRuntime{host: h}, auto)
		s.resolveCapacity(t.Context())
		if s.cfg.MaxSessions != 3 || s.memoryFloor != 0 || s.workingSet != 0 {
			t.Errorf("%s: %d sessions, floor %d; want the limit's 3 and no guard", name, s.cfg.MaxSessions, s.memoryFloor)
		}
		if n := strings.Count(logs.String(), "available memory cannot be read"); n != 1 {
			t.Errorf("%s: %d log lines saying the memory cannot be read: %s", name, n, logs.String())
		}
	}

	// Another runtime that reports a host (Firecracker) keeps the limit
	// sizing, with no guard and no line about memory.
	other := auto
	other.Runtime = config.RuntimeFirecracker
	setMeminfo(t, meminfoText(small>>10, 7000000), nil)
	s, logs = capacityService(t, hostRuntime{host: host}, other)
	if s.resolveCapacity(t.Context()); s.cfg.MaxSessions != 3 || s.memoryFloor != 0 || s.workingSet != 0 || strings.Contains(logs.String(), "memory cannot be read") {
		t.Errorf("non-Docker runtime: %d sessions, floor %d, working set %d; want the limit's 3 and no guard: %s", s.cfg.MaxSessions, s.memoryFloor, s.workingSet, logs.String())
	}

	explicit := auto
	explicit.MaxSessions, explicit.MaxStarting = 5, 2
	s, _ = capacityService(t, hostRuntime{host: host}, explicit)
	s.resolveCapacity(t.Context())
	if s.cfg.MaxSessions != 5 || s.cfg.MaxStarting != 2 || s.memoryFloor != 0 {
		t.Errorf("explicit caps: %d, %d, floor %d; want 5, 2 and no guard", s.cfg.MaxSessions, s.cfg.MaxStarting, s.memoryFloor)
	}
	// An explicit session cap with auto starts: no guard either, and the
	// starts as before (half the CPUs, at most what the limit fits).
	explicit.MaxStarting = config.CapacityAuto
	s, _ = capacityService(t, hostRuntime{host: host}, explicit)
	if s.resolveCapacity(t.Context()); s.cfg.MaxSessions != 5 || s.cfg.MaxStarting != 3 || s.memoryFloor != 0 {
		t.Errorf("explicit sessions, auto starts: %d, %d, floor %d; want 5, 3, no guard", s.cfg.MaxSessions, s.cfg.MaxStarting, s.memoryFloor)
	}
}

// With a network per session, auto is also bounded by the networks the
// daemon can still allocate, less one per browser of each warm pool's size.
func TestResolveCapacityNetworks(t *testing.T) {
	const small = 8342253568
	host := runtime.Host{CPUs: 8, Memory: small, Daemon: localDaemon}
	auto := config.Config{Runtime: config.RuntimeDocker, MaxSessions: config.CapacityAuto, MaxStarting: config.CapacityAuto, Memory: 2 << 30, NanoCPUs: 2e9, SessionWorkingSet: 768 << 20, HostMemoryFloor: config.CapacityAuto}
	setMeminfo(t, meminfoText(small>>10, 7000000), nil)
	for _, c := range []struct {
		name      string
		networks  runtime.Networks
		pools     []config.WarmPool
		want      int
		bound     string
		assumedIn bool
	}{
		{"stock daemon", runtime.Networks{Free: 27, Assumed: true}, nil, 9, "bound=memory", true},
		{"stock daemon, pool of 5", runtime.Networks{Free: 27, Assumed: true}, []config.WarmPool{{Name: "default", Size: 5, Max: 20}}, 9, "bound=memory", true},
		{"few networks", runtime.Networks{Free: 6}, nil, 6, "bound=networks", false},
		{"raised pools", runtime.Networks{Free: 256}, []config.WarmPool{{Name: "default", Size: 2, Max: 8}}, 9, "bound=memory", false},
		{"pools hold them all", runtime.Networks{Free: 4}, []config.WarmPool{{Name: "default", Size: 2, Max: 8}}, 2, "bound=networks", false},
		{"pools hold more", runtime.Networks{Free: 4}, []config.WarmPool{{Name: "default", Size: 5, Max: 20}}, 1, "bound=networks", false},
		{"shared network", runtime.Networks{Free: -1}, nil, 9, "bound=memory", false},
	} {
		cfg := auto
		cfg.Warm.Pools = c.pools
		n := c.networks
		s, logs := capacityService(t, networkedHost{hostRuntime{host: host, networks: &n}}, cfg)
		s.pools = &pools{cfg: c.pools, pooler: fakePooler{}}
		s.resolveCapacity(t.Context())
		if s.cfg.MaxSessions != c.want || !strings.Contains(logs.String(), c.bound) {
			t.Errorf("%s: %d sessions, want %d (%s): %s", c.name, s.cfg.MaxSessions, c.want, c.bound, logs.String())
		}
		if got := strings.Contains(logs.String(), "assumed Docker's defaults"); got != c.assumedIn {
			t.Errorf("%s: log says the pools were assumed: %v, want %v", c.name, got, c.assumedIn)
		}
	}
}

// Pools reserve their size, not their ceiling: on a stock daemon with 27
// networks free (the compose stack holds 4 of 31), hosts that ran at the
// limit's sizing still run at least as many sessions.
func TestNetworkBoundReservesPoolSize(t *testing.T) {
	for _, c := range []struct {
		name                 string
		gib                  int64
		cpus, poolSize, want int
		bound                string
	}{
		{"16 GiB, pool 7", 16, 8, 7, 16, "bound=cpu"},       // max 28 reserved: 1
		{"32 GiB, pool 5", 32, 16, 5, 22, "bound=networks"}, // max 20 reserved: 7
		{"64 GiB, pool 2", 64, 16, 2, 25, "bound=networks"}, // max 8 reserved: 19
	} {
		total := (c.gib<<30 - c.gib<<30/34) >> 10 << 10 // what the kernel reports, about 97%, in whole kB
		setMeminfo(t, meminfoText(total>>10, total>>10/2), nil)
		host := runtime.Host{CPUs: c.cpus, Memory: total, Daemon: localDaemon}
		cfg := config.Config{Runtime: config.RuntimeDocker, MaxSessions: config.CapacityAuto, MaxStarting: config.CapacityAuto, Memory: 2 << 30, NanoCPUs: 2e9, SessionWorkingSet: 768 << 20, HostMemoryFloor: config.CapacityAuto}
		cfg.Warm.Pools = []config.WarmPool{{Name: "default", Size: c.poolSize, Max: max(4*c.poolSize, 4)}}
		n := runtime.Networks{Free: 27, Assumed: true}
		s, logs := capacityService(t, networkedHost{hostRuntime{host: host, networks: &n}}, cfg)
		s.pools = &pools{cfg: cfg.Warm.Pools, pooler: fakePooler{}}
		s.resolveCapacity(t.Context())
		if s.cfg.MaxSessions != c.want || !strings.Contains(logs.String(), c.bound) {
			t.Errorf("%s: %d sessions, want %d (%s): %s", c.name, s.cfg.MaxSessions, c.want, c.bound, logs.String())
		}
	}
}

type fakePooler struct{ runtime.Pooler }

// The guard refuses under the floor and admits above it; it is off without
// a floor, and a failed read does not refuse.
func TestHostMemoryLow(t *testing.T) {
	s := &Service{memoryFloor: 800 << 20}
	setMeminfo(t, meminfoText(8<<20, 700<<10), nil)
	if !s.hostMemoryLow() {
		t.Error("700 MiB available under an 800 MiB floor is not low")
	}
	setMeminfo(t, meminfoText(8<<20, 900<<10), nil)
	if s.hostMemoryLow() {
		t.Error("900 MiB available over an 800 MiB floor is low")
	}
	setMeminfo(t, "", errors.New("gone"))
	if s.hostMemoryLow() {
		t.Error("a failed read refuses")
	}
	setMeminfo(t, meminfoText(8<<20, 1), nil)
	if (&Service{}).hostMemoryLow() {
		t.Error("no floor, yet low")
	}
}

// Every start failure names its cause when the runtime's error shows one.
func TestStartDetailNamesTheCause(t *testing.T) {
	for err, want := range map[error]string{
		fmt.Errorf("docker create: %w", context.DeadlineExceeded):                                                                          "docker create timed out: the start timeout",
		fmt.Errorf("docker start: %w", context.DeadlineExceeded):                                                                           "docker start timed out: the start timeout",
		context.DeadlineExceeded:                                                                                                           "could not start session container: the start timeout",
		errors.New("docker start: Error response from daemon: fork/exec /usr/bin/runc: cannot allocate memory"):                            "out of memory on the session host: docker start:",
		errors.New("docker create: Error response from daemon: all predefined address pools have been fully subnetted"):                    "address pool exhausted: docker create:",
		errors.New("docker start: Error response from daemon: driver failed programming external connectivity: port is already allocated"): "ports exhausted:",
		errors.New("docker create: Error response from daemon: No such image: openbase/browser:gone"):                                      "browser image missing (OPENBASE_BROWSER_IMAGE): docker create:",
	} {
		if d := startDetail(err); !strings.Contains(d, want) {
			t.Errorf("startDetail(%v) = %q, want it to contain %q", err, d, want)
		}
	}
}
