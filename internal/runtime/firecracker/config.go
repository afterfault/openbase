// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package firecracker

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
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

// tapPrefix names the tap devices the driver makes, one per microVM:
// obfct0, obfct1, ... Every argument the driver passes to ip is one of these
// names, the operator's bridge (checkBridge) or a fixed word.
const tapPrefix = "obfct"

func tapName(slot int) string { return tapPrefix + strconv.Itoa(slot) }

// isTap reports whether name is one of the driver's tap devices.
func isTap(name string) bool {
	n, ok := strings.CutPrefix(name, tapPrefix)
	if !ok || n == "" {
		return false
	}
	_, err := strconv.ParseUint(n, 10, 32)
	return err == nil
}

// checkBridge accepts a Linux interface name (at most 15 bytes of letters,
// digits, '_', '.' and '-', not starting with '-' so ip cannot read it as an
// option) that is not one of the driver's own tap names, which the driver
// deletes.
func checkBridge(name string) error {
	if name == "" || len(name) > 15 || name[0] == '-' || name == "." || name == ".." ||
		strings.IndexFunc(name, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '.' && r != '-'
		}) >= 0 {
		return fmt.Errorf("firecracker: %q is not a valid bridge name", name)
	}
	if strings.HasPrefix(name, tapPrefix) {
		return errors.New("firecracker: the bridge name must not start with " + tapPrefix + ", which names the microVMs' taps")
	}
	return nil
}

// Base is what the base snapshot's warm agent was started with (base.json).
type Base struct {
	// PoolToken authorizes the claim; every microVM restored from the
	// snapshot starts with it.
	PoolToken  string                 `json:"poolToken"`
	ControlURL string                 `json:"controlUrl"`
	Config     contract.SessionConfig `json:"config"`
}
