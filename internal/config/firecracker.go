// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"errors"
	"net/netip"
	"strconv"
	"time"
)

// RuntimeFirecracker runs each session in a Firecracker microVM restored from
// a memory snapshot. It is experimental (docs/runtimes/firecracker.md).
const RuntimeFirecracker = "firecracker"

// Firecracker configures the experimental Firecracker runtime driver
// (OPENBASE_FIRECRACKER_*).
type Firecracker struct {
	// Dir holds each microVM's sockets and logs, and checkpoints.
	Dir string
	// Binary is the firecracker executable; Snapshot the base snapshot's
	// directory (vm.snap, mem.snap, base.json).
	Binary, Snapshot string
	// Bridge is the host bridge microVM taps join. Its address must be
	// Subnet's first host.
	Bridge string
	Subnet netip.Prefix
	// Memory selects how guest memory is restored: "file" (default), "uffd",
	// or "auto" (uffd with working-set prefetch when Snapshot/ws.json exists,
	// otherwise file).
	Memory string
	// Uffd is true when Memory is explicitly "uffd".
	Uffd bool
	// Prewarm is the number of pre-spawned Firecracker processes and
	// pre-created taps kept ready for restores (0 disables).
	Prewarm int
	// CheckpointTTL is how long a checkpoint is kept for forks.
	CheckpointTTL time.Duration
	// CheckpointDir holds checkpoints; empty means Dir/checkpoints.
	CheckpointDir string
	// FullCheckpoints writes all of guest memory while the source is paused
	// (OPENBASE_FIRECRACKER_CHECKPOINTS=full) instead of only the pages it
	// wrote since its last snapshot or restore (diff, the default).
	FullCheckpoints bool
}

func firecrackerSettings(c *Config) error {
	if setting("FIRECRACKER_EXPERIMENTAL", "") != "true" {
		return errors.New("the firecracker runtime is experimental and not isolated for untrusted users: there is no jailer, so Firecracker runs as root " +
			"next to the control plane. Set OPENBASE_FIRECRACKER_EXPERIMENTAL=true to use it anyway (docs/runtimes/firecracker.md)")
	}
	f := Firecracker{
		Dir: setting("FIRECRACKER_DIR", "/var/lib/openbase/firecracker"), Binary: setting("FIRECRACKER_BINARY", "/usr/local/bin/firecracker"),
		Snapshot: setting("FIRECRACKER_SNAPSHOT", ""), Bridge: setting("FIRECRACKER_BRIDGE", "obfc0"),
	}
	if f.Snapshot == "" {
		return errors.New("OPENBASE_FIRECRACKER_SNAPSHOT is required with the firecracker runtime (the base snapshot's directory)")
	}
	var err error
	if f.Subnet, err = netip.ParsePrefix(setting("FIRECRACKER_SUBNET", "10.210.0.0/16")); err != nil || !f.Subnet.Addr().Is4() || f.Subnet.Bits() > 29 {
		return errors.New("OPENBASE_FIRECRACKER_SUBNET must be an IPv4 prefix of /29 or wider")
	}
	f.Memory = setting("FIRECRACKER_MEMORY", "file")
	switch f.Memory {
	case "auto", "file":
	case "uffd":
		f.Uffd = true
	default:
		return errors.New("OPENBASE_FIRECRACKER_MEMORY must be auto, file or uffd")
	}
	if f.Prewarm, err = strconv.Atoi(setting("FIRECRACKER_PREWARM", "2")); err != nil || f.Prewarm < 0 || f.Prewarm > 64 {
		return errors.New("OPENBASE_FIRECRACKER_PREWARM must be between 0 and 64")
	}
	if f.CheckpointTTL, err = time.ParseDuration(setting("FIRECRACKER_CHECKPOINT_TTL", "1h")); err != nil || f.CheckpointTTL <= 0 {
		return errors.New("invalid OPENBASE_FIRECRACKER_CHECKPOINT_TTL")
	}
	f.CheckpointDir = setting("FIRECRACKER_CHECKPOINT_DIR", "")
	switch setting("FIRECRACKER_CHECKPOINTS", "diff") {
	case "diff":
	case "full":
		f.FullCheckpoints = true
	default:
		return errors.New("OPENBASE_FIRECRACKER_CHECKPOINTS must be diff or full")
	}
	c.Firecracker = f
	return nil
}
