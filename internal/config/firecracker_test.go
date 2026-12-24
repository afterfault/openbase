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
		"OPENBASE_FIRECRACKER_CHECKPOINT_DIR": "", "OPENBASE_FIRECRACKER_CHECKPOINTS": "",
		"OPENBASE_EGRESS_ALLOW": "", "OPENBASE_FIRECRACKER_BRIDGE": "", "OPENBASE_WARM_POOL_SIZE": "",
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
	if c, err = Load(); err != nil || !c.Firecracker.Uffd || c.Firecracker.Memory != "uffd" {
		t.Fatalf("uffd: %v %+v", err, c.Firecracker)
	}
	t.Setenv("OPENBASE_FIRECRACKER_MEMORY", "file")
	if c, err = Load(); err != nil || c.Firecracker.Uffd || c.Firecracker.Memory != "file" {
		t.Fatalf("file: %v %+v", err, c.Firecracker)
	}
	t.Setenv("OPENBASE_FIRECRACKER_MEMORY", "")
	t.Setenv("OPENBASE_FIRECRACKER_PREWARM", "0")
	if c, err = Load(); err != nil || c.Firecracker.Memory != "file" || c.Firecracker.Prewarm != 0 {
		t.Fatalf("auto/prewarm=0: %v %+v", err, c.Firecracker)
	}
	for _, bad := range []string{"-1", "65", "many"} {
		t.Setenv("OPENBASE_FIRECRACKER_PREWARM", bad)
		if _, err = Load(); err == nil {
			t.Errorf("OPENBASE_FIRECRACKER_PREWARM=%q accepted", bad)
		}
	}
	t.Setenv("OPENBASE_FIRECRACKER_PREWARM", "")
	if f.CheckpointDir != "" || f.FullCheckpoints {
		t.Fatalf("checkpoint defaults: %+v", f)
	}
	t.Setenv("OPENBASE_FIRECRACKER_CHECKPOINT_DIR", "/dev/shm/openbase")
	t.Setenv("OPENBASE_FIRECRACKER_CHECKPOINTS", "full")
	if c, err = Load(); err != nil || c.Firecracker.CheckpointDir != "/dev/shm/openbase" || !c.Firecracker.FullCheckpoints {
		t.Fatalf("checkpoint settings: %+v %v", c.Firecracker, err)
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

// TestFirecrackerOffByDefault: with OPENBASE_RUNTIME unset, nothing of the
// runtime is configured, even with every OPENBASE_FIRECRACKER_* setting
// present, and a refused setting there changes nothing.
func TestFirecrackerOffByDefault(t *testing.T) {
	baseEnv(t)
	c, err := Load()
	if err != nil || c.Runtime != RuntimeDocker || c.Firecracker != (Firecracker{}) {
		t.Fatalf("defaults: %q %+v %v", c.Runtime, c.Firecracker, err)
	}
	for k, v := range map[string]string{
		"OPENBASE_FIRECRACKER_EXPERIMENTAL": "true", "OPENBASE_FIRECRACKER_SNAPSHOT": "/srv/fc/base", "OPENBASE_FIRECRACKER_SUBNET": "fd00::/64",
		"OPENBASE_FIRECRACKER_MEMORY": "huge", "OPENBASE_FIRECRACKER_CHECKPOINT_TTL": "-1m", "OPENBASE_FIRECRACKER_BRIDGE": "-batch",
	} {
		t.Setenv(k, v)
	}
	c, err = Load()
	if err != nil || c.Runtime != RuntimeDocker || c.Firecracker != (Firecracker{}) {
		t.Fatalf("with OPENBASE_FIRECRACKER_* set: %q %+v %v", c.Runtime, c.Firecracker, err)
	}
}

func TestFirecrackerRefusalSaysThereIsNoJailer(t *testing.T) {
	firecrackerEnv(t)
	t.Setenv("OPENBASE_FIRECRACKER_EXPERIMENTAL", "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "no jailer") {
		t.Fatalf("err = %v", err)
	}
}

func TestFirecrackerRefusesWarmPools(t *testing.T) {
	for k, v := range map[string]string{"OPENBASE_WARM_POOLS": "default:size=2", "OPENBASE_WARM_POOL_SIZE": "2"} {
		firecrackerEnv(t)
		t.Setenv(k, v)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "not supported with the firecracker runtime") {
			t.Errorf("%s=%s: %v", k, v, err)
		}
		// The same pools are fine with the default runtime.
		t.Setenv("OPENBASE_RUNTIME", "")
		if _, err := Load(); err != nil {
			t.Errorf("%s=%s with docker: %v", k, v, err)
		}
	}
}

func TestFirecrackerRefusesEgressAllowlists(t *testing.T) {
	firecrackerEnv(t)
	t.Setenv("OPENBASE_EGRESS_ALLOW", "10.0.0.0/8")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "OPENBASE_EGRESS_ALLOW") {
		t.Fatalf("err = %v", err)
	}
	// The same allowlist is fine with the default runtime.
	t.Setenv("OPENBASE_RUNTIME", "")
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
}

func TestFirecrackerRefusesBadSettings(t *testing.T) {
	for k, v := range map[string]string{
		"OPENBASE_FIRECRACKER_SNAPSHOT": "", "OPENBASE_FIRECRACKER_SUBNET": "fd00::/64", "OPENBASE_FIRECRACKER_MEMORY": "huge",
		"OPENBASE_FIRECRACKER_CHECKPOINT_TTL": "-1m", "OPENBASE_FIRECRACKER_CHECKPOINTS": "incremental",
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
