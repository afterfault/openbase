// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package firecracker

import (
	"strings"
	"testing"
)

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
