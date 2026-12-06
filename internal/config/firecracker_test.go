// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"strings"
	"testing"
)

func firecrackerEnv(t *testing.T) {
	t.Helper()
	baseEnv(t)
	for k, v := range map[string]string{
		"OPENBASE_RUNTIME": "firecracker", "OPENBASE_FIRECRACKER_EXPERIMENTAL": "true", "OPENBASE_FIRECRACKER_SNAPSHOT": "/srv/fc/base",
		"OPENBASE_FIRECRACKER_SUBNET": "", "OPENBASE_FIRECRACKER_MEMORY": "", "OPENBASE_FIRECRACKER_CHECKPOINT_TTL": "", "OPENBASE_WARM_POOLS": "",
	} {
		t.Setenv(k, v)
	}
}

func TestFirecrackerSettings(t *testing.T) {
	firecrackerEnv(t)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	f := c.Firecracker
	if c.Runtime != RuntimeFirecracker || f.Snapshot != "/srv/fc/base" || f.Subnet.String() != "10.210.0.0/16" || f.Uffd || f.Bridge != "obfc0" || f.CheckpointTTL.String() != "1h0m0s" {
		t.Fatalf("%+v", f)
	}
	t.Setenv("OPENBASE_FIRECRACKER_MEMORY", "uffd")
	if c, err = Load(); err != nil || !c.Firecracker.Uffd {
		t.Fatalf("uffd: %v", err)
	}
}

func TestFirecrackerNeedsTheExperimentalFlag(t *testing.T) {
	for _, v := range []string{"", "1", "yes", "false"} {
		firecrackerEnv(t)
		t.Setenv("OPENBASE_FIRECRACKER_EXPERIMENTAL", v)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "experimental") {
			t.Errorf("%q: %v", v, err)
		}
	}
}

func TestFirecrackerRefusesBadSettings(t *testing.T) {
	for k, v := range map[string]string{
		"OPENBASE_FIRECRACKER_SNAPSHOT": "", "OPENBASE_FIRECRACKER_SUBNET": "fd00::/64", "OPENBASE_FIRECRACKER_MEMORY": "huge",
		"OPENBASE_FIRECRACKER_CHECKPOINT_TTL": "-1m", "OPENBASE_WARM_POOLS": "default=2",
	} {
		firecrackerEnv(t)
		t.Setenv(k, v)
		if v == "" {
			t.Setenv(k, "")
		}
		if _, err := Load(); err == nil {
			t.Errorf("%s=%q accepted", k, v)
		}
	}
	firecrackerEnv(t)
	t.Setenv("OPENBASE_FIRECRACKER_SUBNET", "10.0.0.0/30")
	if _, err := Load(); err == nil {
		t.Error("a /30 leaves no room for microVMs")
	}
}
