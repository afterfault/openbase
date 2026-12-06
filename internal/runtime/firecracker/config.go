// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package firecracker

import (
	"net/netip"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// Config configures the driver (OPENBASE_FIRECRACKER_*).
type Config struct {
	// Dir holds each microVM's sockets and console log, and checkpoints.
	Dir string
	// Binary is the firecracker executable.
	Binary string
	// Snapshot is the base snapshot's directory: vm.snap, mem.snap and
	// base.json, written by bench/firecracker (fcspike boot).
	Snapshot string
	// Bridge is the host bridge each microVM's tap joins; its address is
	// Subnet's first host, the microVMs' gateway.
	Bridge string
	// Subnet is an IPv4 prefix; microVMs take addresses from its third host on.
	Subnet netip.Prefix
	// Uffd serves guest memory from a userfaultfd page server, which copies
	// each page into the microVM's own memory as it is first touched. Off,
	// the snapshot file is mapped copy-on-write: pages a microVM only reads
	// stay shared with every other microVM restored from it.
	Uffd bool
	// CheckpointTTL is how long Maintain keeps a checkpoint for forks.
	CheckpointTTL time.Duration
}

// Base is what the base snapshot's warm agent was started with (base.json).
type Base struct {
	// PoolToken authorizes the claim; every microVM restored from the
	// snapshot starts with it.
	PoolToken  string                 `json:"poolToken"`
	ControlURL string                 `json:"controlUrl"`
	Config     contract.SessionConfig `json:"config"`
}
