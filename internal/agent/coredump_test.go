// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

// A process the agent starts must not be able to dump core: on hosts whose
// kernel.core_pattern pipes to systemd-coredump or apport, a crashed renderer
// stays alive until its whole memory has been streamed to the host, so the
// crash is reported minutes late and the dump lands on the host's disk.
func TestDisableCoreDumpsReachesChildren(t *testing.T) {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &lim); err != nil {
		t.Fatal(err)
	}
	if lim.Max == 0 {
		t.Skip("this test process already cannot dump core (hard RLIMIT_CORE is 0)")
	}
	// Start from dumps allowed, as in a container on a Docker host whose
	// daemon runs with LimitCORE=infinity.
	lim.Cur = lim.Max
	if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &lim); err != nil {
		t.Fatal(err)
	}
	if got := childCoreLimits(t); got == "0 0" {
		t.Fatalf("the child already had core dumps off before disableCoreDumps; the test proves nothing")
	}
	if err := disableCoreDumps(); err != nil {
		t.Fatal(err)
	}
	if got := childCoreLimits(t); got != "0 0" {
		t.Fatalf("child core limits (soft hard) = %q, want \"0 0\"", got)
	}
}

// childCoreLimits is the soft and hard core size limits a new child sees.
func childCoreLimits(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("sh", "-c", "echo $(ulimit -S -c) $(ulimit -H -c)").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}
