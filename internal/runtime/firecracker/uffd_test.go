// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package firecracker

import (
	"testing"
)

func TestCompilePrefetch(t *testing.T) {
	const pageSize = 4096
	mem := make([]byte, 10*pageSize)
	// Non-zero pages at 1, 2, 5, 6; zero pages at 0, 3, 4, 7.
	mem[1*pageSize+16] = 1
	mem[2*pageSize+8] = 2
	mem[5*pageSize] = 5
	mem[6*pageSize+4088] = 6
	ps := &PageServer{mem: mem}

	// Fault order with duplicates and an out-of-bounds offset.
	offs := []uint64{
		5 * pageSize,
		6 * pageSize,
		5 * pageSize, // duplicate
		3 * pageSize,
		4 * pageSize,
		1 * pageSize,
		2 * pageSize,
		100 * pageSize, // out of bounds
	}

	// Sorted (window=0): coalesces (1,2) non-zero, (3,4) zero, (5,6) non-zero.
	sorted := ps.CompilePrefetch(offs, pageSize, 0)
	if sorted.Pages() != 6 || sorted.Runs() != 3 {
		t.Fatalf("sorted: pages=%d runs=%d (%+v)", sorted.Pages(), sorted.Runs(), sorted.runs)
	}
	if sorted.runs[0] != (prefetchRun{off: 1 * pageSize, length: 2 * pageSize, isZero: false}) ||
		sorted.runs[1] != (prefetchRun{off: 3 * pageSize, length: 2 * pageSize, isZero: true}) ||
		sorted.runs[2] != (prefetchRun{off: 5 * pageSize, length: 2 * pageSize, isZero: false}) {
		t.Fatalf("sorted runs: %+v", sorted.runs)
	}

	// Fault order (window=1): keeps first-touch order (5,6), (3,4), (1,2).
	fo := ps.CompilePrefetch(offs, pageSize, 1)
	if fo.Pages() != 6 || fo.Runs() != 3 {
		t.Fatalf("fault-order: pages=%d runs=%d (%+v)", fo.Pages(), fo.Runs(), fo.runs)
	}
	if fo.runs[0].off != 5*pageSize || fo.runs[1].off != 3*pageSize || fo.runs[2].off != 1*pageSize {
		t.Fatalf("fault-order runs: %+v", fo.runs)
	}

	if ps.CompilePrefetch(nil, pageSize, 1) != nil {
		t.Fatal("empty offsets returned non-nil plan")
	}
}
