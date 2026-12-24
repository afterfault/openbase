// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package firecracker

import (
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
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
	// Memory selects how guest memory is restored: "" or "auto" uses uffd with
	// working-set prefetch when Snapshot/ws.json exists and file otherwise;
	// "file" always maps the snapshot copy-on-write; "uffd" always uses uffd.
	Memory string
	// Uffd serves guest memory from a userfaultfd page server, which copies
	// each page into the microVM's own memory as it is first touched
	// (equivalent to Memory: "uffd").
	Uffd bool
	// Prewarm is the number of pre-spawned Firecracker processes and
	// pre-created taps kept ready for restores (0 disables). Call Close to
	// release pre-warmed resources on shutdown.
	Prewarm int
	// CheckpointTTL is how long Maintain keeps a checkpoint for forks.
	CheckpointTTL time.Duration
	// CheckpointDir holds checkpoints; empty means Dir/checkpoints. Each
	// checkpoint takes as much room as guest memory, and a RAM-backed
	// directory (tmpfs) keeps the source's pause shortest.
	CheckpointDir string
	// FullCheckpoints writes all of guest memory while the source is paused,
	// at every checkpoint. Off, microVMs are loaded with dirty page tracking
	// and a checkpoint writes only the pages the guest wrote since its last
	// snapshot or restore while it is paused, and copies the rest from that
	// snapshot's memory file once it runs again.
	FullCheckpoints bool
	// syncCheckpoints has Firecracker fsync a checkpoint before the source
	// resumes, as checkpoints were before diff checkpoints (tests compare).
	syncCheckpoints bool
}

// checkpoints is the directory checkpoints are written to.
func (c Config) checkpoints() string {
	if c.CheckpointDir != "" {
		return c.CheckpointDir
	}
	return filepath.Join(c.Dir, "checkpoints")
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

// maxSocketPath is the longest path a Unix socket may have: sun_path holds
// 108 bytes, the last of which ends the string.
const maxSocketPath = 107

// longestSocket is the longest Unix socket path the driver makes under dir:
// a microVM's uffd.sock (its other sockets, api.sock and v.sock, are
// shorter) in vms/<id>, where an id is "fc-" and 16 hex digits.
func longestSocket(dir string) string {
	return filepath.Join(dir, "vms", "fc-"+strings.Repeat("0", 16), "uffd.sock")
}

// checkSocketDir refuses a state directory too long for the sockets the
// driver makes in it: Firecracker would exit before its API socket opened,
// and the page server could not bind.
func checkSocketDir(dir string) error {
	if p := longestSocket(dir); len(p) > maxSocketPath {
		return fmt.Errorf("firecracker: the directory %s is too long: the microVM sockets made under it (such as %s, %d bytes) exceed the Unix socket path limit of 108 bytes including its ending NUL; set OPENBASE_FIRECRACKER_DIR to a path of at most %d bytes",
			dir, p, len(p), len(dir)-(len(p)-maxSocketPath))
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
