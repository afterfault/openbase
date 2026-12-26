// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package firecracker

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The checkpoint directory can be one that holds other things, such as
// /dev/shm. Only expired checkpoints go.
func TestMaintainDeletesOnlyExpiredCheckpoints(t *testing.T) {
	dir := t.TempDir()
	d := &Driver{cfg: Config{Dir: t.TempDir(), CheckpointDir: dir, CheckpointTTL: time.Hour}}
	const expired, fresh, file = "0123456789abcdef01234567", "0123456789abcdef89abcdef", "ffffffffffffffffffffffff"
	for _, name := range []string{expired, fresh, "postgres", "0123456789ABCDEF01234567", "0123456789abcdef0123456"} {
		if err := os.MkdirAll(filepath.Join(dir, name, "data"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.Create(filepath.Join(dir, file)) //nolint:forbidigo // a stand-in for another program's file
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, e := range entries {
		if e.Name() != fresh {
			if err := os.Chtimes(filepath.Join(dir, e.Name()), old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := d.Maintain(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		_, err := os.Stat(filepath.Join(dir, e.Name()))
		if gone := os.IsNotExist(err); gone != (e.Name() == expired) {
			t.Errorf("%s: deleted %v", e.Name(), gone)
		}
	}
}

// A pre-warmed microVM never holds a slot that has no address in the subnet.
func TestMakeWarmStopsAtTheSubnet(t *testing.T) {
	d := &Driver{cfg: Config{Dir: t.TempDir(), Subnet: netip.MustParsePrefix("10.99.0.0/29")}, slots: map[int]bool{}}
	for range 5 { // a /29 has five guest addresses
		d.allocSlot()
	}
	if _, err := d.makeWarm(t.Context()); err == nil || !strings.Contains(err.Error(), "is full") {
		t.Fatalf("a sixth microVM on a /29: %v", err)
	}
	if len(d.slots) != 5 {
		t.Errorf("the refused slot is still taken: %v", d.slots)
	}
}
