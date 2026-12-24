// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package firecracker

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// handshake connects to a page server session the way Firecracker does, handing
// over a pipe's read end in place of a userfaultfd: closing the returned
// writer is the microVM's end, as serve sees it (POLLHUP).
func handshake(t *testing.T, ps *PageServer) (*UffdSession, *os.File) {
	t.Helper()
	sock := filepath.Join(stateDir(t), "uffd.sock")
	s, err := ps.Listen(sock, false)
	if err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close() //nolint:errcheck // the session has its own copy
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close() //nolint:errcheck // handshake only
	body, _ := json.Marshal([]uffdRegion{{Base: 1 << 40, Size: uint64(len(ps.mem)), PageSize: 4096}})
	if _, _, err := c.WriteMsgUnix(body, unix.UnixRights(int(r.Fd())), nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Ready():
	case <-time.After(10 * time.Second):
		t.Fatal("no handshake")
	}
	return s, w
}

func testPages(t *testing.T, pages int) *PageServer {
	t.Helper()
	mem := filepath.Join(t.TempDir(), "mem.snap")
	if err := os.WriteFile(mem, make([]byte, pages*4096), 0o600); err != nil {
		t.Fatal(err)
	}
	ps, err := NewPageServer(mem)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

// A microVM that dies while its working set is still being prefetched: the
// session closes the userfaultfd, whose number the kernel gives to the next
// file opened, such as another microVM's userfaultfd. Prefetching must not
// use the number after that. The race detector sees an unguarded use.
func TestPrefetchStopsWhenTheVMDies(t *testing.T) {
	ps := testPages(t, 4096)
	defer ps.Close() //nolint:errcheck // test mapping
	var offs []uint64
	for i := uint64(0); i < 4096; i += 2 { // no two adjacent: one run per page
		offs = append(offs, i*4096)
	}
	plan := ps.CompilePrefetch(offs, 4096, 1)
	for range 20 {
		s, vm := handshake(t, ps)
		prefetched := make(chan struct{})
		go func() { defer close(prefetched); s.PrefetchPlan(plan, false) }()
		_ = vm.Close()
		<-s.Done()
		s.uffdMu.RLock()
		fd := s.uffd
		s.uffdMu.RUnlock()
		if fd != -1 {
			t.Fatalf("the session ended but still names descriptor %d", fd)
		}
		<-prefetched
		_ = s.Close()
	}
}

// Closing the page server under a running microVM keeps the snapshot mapped
// until that microVM ends, and refuses new ones.
func TestPageServerCloseWaitsForSessions(t *testing.T) {
	ps := testPages(t, 4)
	s, vm := handshake(t, ps)
	if err := ps.Close(); err != nil {
		t.Fatal(err)
	}
	if !zero(ps.mem) { // faults (and kills the test) if it was unmapped
		t.Fatal("the mapping changed")
	}
	if _, err := ps.Listen(filepath.Join(stateDir(t), "uffd.sock"), false); err == nil {
		t.Fatal("a closed page server took a new session")
	}
	_ = vm.Close()
	<-s.Done()
	_ = s.Close()
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.sessions != 0 {
		t.Fatalf("sessions = %d after the last ended", ps.sessions)
	}
}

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
		100 * pageSize,               // out of bounds
		^uint64(0) &^ (pageSize - 1), // out of bounds, and wraps when a page is added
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
