// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"math"
	"testing"
)

// The guard admits a start only while the available memory, less the
// working set of it and of every start the host does not show yet, stays
// at or above the floor.
func TestMemoryGuardRoom(t *testing.T) {
	const mib = 1 << 20
	g := MemoryGuard{Available: 1024*mib + 3*768*mib + 100*mib, Floor: 1024 * mib, WorkingSet: 768 * mib}
	for unseen, want := range map[int]int{0: 3, 1: 2, 3: 0, 9: 0} {
		if got := g.Room(unseen); got != want {
			t.Errorf("%d unseen: room %d, want %d", unseen, got, want)
		}
	}
	for name, c := range map[string]struct {
		g    MemoryGuard
		want int
	}{
		"no floor":            {MemoryGuard{Available: 1}, math.MaxInt},
		"under the floor":     {MemoryGuard{Available: 900 * mib, Floor: 1024 * mib, WorkingSet: 768 * mib}, 0},
		"just over":           {MemoryGuard{Available: 1024*mib + 767*mib, Floor: 1024 * mib, WorkingSet: 768 * mib}, 0},
		"exactly one":         {MemoryGuard{Available: 1024*mib + 768*mib, Floor: 1024 * mib, WorkingSet: 768 * mib}, 1},
		"no working set":      {MemoryGuard{Available: 2048 * mib, Floor: 1024 * mib}, math.MaxInt},
		"no working set, low": {MemoryGuard{Available: 512 * mib, Floor: 1024 * mib}, 0},
	} {
		if got := c.g.Room(0); got != c.want {
			t.Errorf("%s: room %d, want %d", name, got, c.want)
		}
	}
}
