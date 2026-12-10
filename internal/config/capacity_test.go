// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import "testing"

// The working set auto capacity sizes a host by, and the memory floor that
// guards that sizing: defaults, explicit sizes, and values that must be
// refused rather than read as something else.
func TestCapacityMemorySettings(t *testing.T) {
	baseEnv(t)
	t.Setenv("OPENBASE_SESSION_WORKING_SET", "")
	t.Setenv("OPENBASE_HOST_MEMORY_FLOOR", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.SessionWorkingSet != 512<<20 || c.HostMemoryFloor != CapacityAuto {
		t.Fatalf("defaults: working set %d, floor %d; want 512 MiB and auto", c.SessionWorkingSet, c.HostMemoryFloor)
	}
	t.Setenv("OPENBASE_SESSION_WORKING_SET", "768m")
	t.Setenv("OPENBASE_HOST_MEMORY_FLOOR", "1g")
	if c, err = Load(); err != nil || c.SessionWorkingSet != 768<<20 || c.HostMemoryFloor != 1<<30 {
		t.Fatalf("set: working set %d, floor %d, %v", c.SessionWorkingSet, c.HostMemoryFloor, err)
	}
	t.Setenv("OPENBASE_HOST_MEMORY_FLOOR", "auto")
	if c, err = Load(); err != nil || c.HostMemoryFloor != CapacityAuto {
		t.Fatalf("auto floor: %d, %v", c.HostMemoryFloor, err)
	}
	for k, vals := range map[string][]string{
		"OPENBASE_SESSION_WORKING_SET": {"0", "-1", "512x", "9999999999999t", "auto"},
		"OPENBASE_HOST_MEMORY_FLOOR":   {"0", "-5m", "lots", "1g;rm", "AUTO"},
	} {
		for _, v := range vals {
			t.Setenv("OPENBASE_SESSION_WORKING_SET", "")
			t.Setenv("OPENBASE_HOST_MEMORY_FLOOR", "")
			t.Setenv(k, v)
			if _, err := Load(); err == nil {
				t.Errorf("%s=%q loaded", k, v)
			}
		}
	}
}
