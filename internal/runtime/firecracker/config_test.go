// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package firecracker

import (
	"strings"
	"testing"
)

func TestCheckSocketDir(t *testing.T) {
	// The longest socket is dir + "/vms/fc-<16 hex>/uffd.sock", 34 bytes
	// more than dir: a directory of 73 bytes fits, 74 does not.
	fits := "/" + strings.Repeat("a", 72)
	if err := checkSocketDir(fits); err != nil {
		t.Fatalf("%d-byte directory refused: %v", len(fits), err)
	}
	if n := len(longestSocket(fits)); n != maxSocketPath {
		t.Fatalf("longest socket under a %d-byte directory is %d bytes, want %d", len(fits), n, maxSocketPath)
	}
	long := fits + "b"
	err := checkSocketDir(long)
	if err == nil || !strings.Contains(err.Error(), long) || !strings.Contains(err.Error(), "108 bytes") || !strings.Contains(err.Error(), "at most 73 bytes") {
		t.Fatalf("%d-byte directory: %v", len(long), err)
	}
}

func TestTapNames(t *testing.T) {
	if tapName(0) != "obfct0" || tapName(65532) != "obfct65532" {
		t.Fatalf("%s %s", tapName(0), tapName(65532))
	}
	for _, n := range []string{"obfct0", "obfct7", "obfct65532"} {
		if !isTap(n) {
			t.Errorf("%s is a tap", n)
		}
	}
	// The default bridge, other interfaces and look-alikes are never taps,
	// so the driver never deletes them.
	for _, n := range []string{"obfc0", "obfct", "obfct-1", "obfct1x", "obfcta", "fcbr0", "eth0", "obfct99999999999"} {
		if isTap(n) {
			t.Errorf("%s is not a tap", n)
		}
	}
}

func TestCheckBridge(t *testing.T) {
	for _, n := range []string{"obfc0", "fcbr0", "br-1a2b.10", "x_y"} {
		if err := checkBridge(n); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
	// What ip could read as an option, a second argument or a path, names
	// longer than the kernel takes, and the driver's own tap names.
	for _, n := range []string{"", "-batch", "--help", "a b", "br0;id", "br/0", "..", ".", strings.Repeat("b", 16), "obfct0", "obfct"} {
		if err := checkBridge(n); err == nil {
			t.Errorf("%q accepted", n)
		}
	}
}
