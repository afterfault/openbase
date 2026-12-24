// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package firecracker

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// A PageServer answers the guest-memory page faults of microVMs restored with
// the Uffd backend, from one snapshot memory file mapped once and shared by
// all of them. Every page it serves is copied into the faulting VM
// (UFFDIO_COPY), so restored pages are private to each clone; all-zero pages
// map the shared zero page instead (UFFDIO_ZEROPAGE) until written.
type PageServer struct {
	mem []byte

	mu       sync.Mutex
	sessions int
	closed   bool
}

// NewPageServer maps the snapshot memory file read-only.
func NewPageServer(memPath string) (*PageServer, error) {
	f, err := os.Open(memPath) //nolint:gosec // operator-configured snapshot
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // the mapping keeps the file
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	mem, err := unix.Mmap(int(f.Fd()), 0, int(st.Size()), unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		return nil, err
	}
	return &PageServer{mem: mem}, nil
}

// Close refuses new sessions and unmaps the memory file once the last one
// serving ends: a microVM that is still running may fault a page in from it.
func (p *PageServer) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	if p.sessions > 0 {
		return nil
	}
	return unix.Munmap(p.mem)
}

func (p *PageServer) acquire() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("firecracker: the page server is closed")
	}
	p.sessions++
	return nil
}

func (p *PageServer) releaseSession() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sessions--
	if p.closed && p.sessions == 0 {
		_ = unix.Munmap(p.mem)
	}
}

// uffdRegion is Firecracker's GuestRegionUffdMapping.
type uffdRegion struct {
	Base     uint64 `json:"base_host_virt_addr"`
	Size     uint64 `json:"size"`
	Offset   uint64 `json:"offset"`
	PageSize uint64 `json:"page_size"`
}

// UffdSession serves one microVM.
type UffdSession struct {
	p  *PageServer
	ln *net.UnixListener
	// uffd is written by run only. Prefetching, which runs beside it, holds
	// uffdMu for each copy, so run never closes the descriptor under a copy
	// that would then act on whatever took its number (another microVM's).
	uffdMu  sync.RWMutex
	uffd    int
	wakefd  int
	regions []uffdRegion
	// Faults counts pages copied on demand, Zero pages mapped as zero,
	// Prefetched pages copied ahead of a fault.
	Faults, Zero, Prefetched atomic.Int64
	ready                    chan struct{}
	stop                     chan struct{}
	done                     chan struct{}
	err                      error
	mu                       sync.Mutex
	record                   []uint64
	recording                bool
}

// Listen opens the socket Firecracker connects to on restore and serves
// the VM that connects, once.
func (p *PageServer) Listen(sock string, record bool) (*UffdSession, error) {
	_ = os.Remove(sock)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		return nil, err
	}
	wfd, err := unix.Eventfd(0, unix.EFD_NONBLOCK|unix.EFD_CLOEXEC)
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	s := &UffdSession{p: p, ln: ln, uffd: -1, wakefd: wfd, recording: record, ready: make(chan struct{}),
		stop: make(chan struct{}), done: make(chan struct{})}
	if err := p.acquire(); err != nil {
		_ = ln.Close()
		_ = unix.Close(wfd)
		return nil, err
	}
	go s.run()
	return s, nil
}

// Ready is closed once the VM has handed over its userfaultfd.
func (s *UffdSession) Ready() <-chan struct{} { return s.ready }

// Done is closed when the session's serving goroutine exits.
func (s *UffdSession) Done() <-chan struct{} { return s.done }

// Close stops serving; the VM must already be gone.
func (s *UffdSession) Close() error {
	select {
	case <-s.stop:
	default:
		close(s.stop)
	}
	if s.wakefd >= 0 {
		var one [8]byte
		one[0] = 1
		_, _ = unix.Write(s.wakefd, one[:])
	}
	_ = s.ln.Close()
	<-s.done
	if s.wakefd >= 0 {
		_ = unix.Close(s.wakefd)
		s.wakefd = -1
	}
	return s.err
}

// Recorded returns the file offsets of the pages faulted so far, in order.
func (s *UffdSession) Recorded() []uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]uint64(nil), s.record...)
}

func (s *UffdSession) run() {
	defer close(s.done)
	defer s.p.releaseSession()
	defer func() {
		s.uffdMu.Lock()
		defer s.uffdMu.Unlock()
		if s.uffd >= 0 {
			_ = unix.Close(s.uffd)
			s.uffd = -1
		}
	}()
	c, err := s.ln.AcceptUnix()
	_ = s.ln.Close()
	if err != nil {
		s.err = err
		return
	}
	defer c.Close() //nolint:errcheck // handshake only
	buf, oob := make([]byte, 64<<10), make([]byte, unix.CmsgSpace(4))
	n, oobn, _, _, err := c.ReadMsgUnix(buf, oob)
	if err != nil {
		s.err = err
		return
	}
	msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		s.err = fmt.Errorf("uffd handshake: %w", err)
		return
	}
	if len(msgs) != 1 {
		s.err = errors.New("uffd handshake: no descriptor")
		return
	}
	fds, err := unix.ParseUnixRights(&msgs[0])
	if err != nil {
		s.err = fmt.Errorf("uffd handshake: %w", err)
		return
	}
	if len(fds) != 1 {
		s.err = errors.New("uffd handshake: no descriptor")
		return
	}
	s.uffd = fds[0]
	if err := json.Unmarshal(buf[:n], &s.regions); err != nil {
		s.err = fmt.Errorf("uffd handshake: mappings %q: %w", buf[:n], err)
		return
	}
	if len(s.regions) == 0 {
		s.err = errors.New("uffd handshake: no mappings")
		return
	}
	var total uint64
	for _, r := range s.regions {
		total += r.Size
		if r.PageSize == 0 {
			s.err = errors.New("uffd handshake: page size 0")
			return
		}
	}
	if total > uint64(len(s.p.mem)) {
		s.err = fmt.Errorf("uffd handshake: guest memory %d exceeds the snapshot's %d", total, len(s.p.mem))
		return
	}
	close(s.ready)
	s.err = s.serve()
}

// uffd_msg (32 bytes) event codes.
const (
	uffdEventPagefault = 0x12
	uffdEventRemove    = 0x15
	uffdioCopy         = 0xc028aa03
	uffdioZeropage     = 0xc020aa04
	uffdioModeDontwake = 1 << 0
)

func (s *UffdSession) serve() error {
	msgs := make([]byte, 32*64)
	var retry []uint64
	pfd := []unix.PollFd{
		{Fd: int32(s.uffd), Events: unix.POLLIN},   //nolint:gosec // fd fits
		{Fd: int32(s.wakefd), Events: unix.POLLIN}, //nolint:gosec // fd fits
	}
	for {
		select {
		case <-s.stop:
			return nil
		default:
		}
		timeout := -1
		if len(retry) > 0 {
			timeout = 1
		}
		if _, err := unix.Poll(pfd, timeout); err != nil && !errors.Is(err, unix.EINTR) {
			return err
		}
		if pfd[1].Revents&unix.POLLIN != 0 {
			return nil
		}
		if pfd[0].Revents&(unix.POLLHUP|unix.POLLERR) != 0 {
			return nil
		}
		var again []uint64
		for _, a := range retry {
			if !s.fill(a) {
				again = append(again, a)
			}
		}
		retry = again
		if pfd[0].Revents&unix.POLLIN == 0 {
			continue
		}
		n, err := unix.Read(s.uffd, msgs)
		if errors.Is(err, unix.EAGAIN) {
			continue
		}
		if err != nil {
			return err
		}
		for off := 0; off+32 <= n; off += 32 {
			m := msgs[off : off+32]
			switch m[0] {
			case uffdEventPagefault:
				addr := binary.LittleEndian.Uint64(m[16:24])
				if !s.fill(addr) {
					retry = append(retry, addr)
				}
			case uffdEventRemove:
				// Balloon: nothing to do until we use one; pages removed
				// and faulted again would need zeroing (see Firecracker's
				// handling-page-faults-on-snapshot-resume.md).
			}
		}
	}
}

// fill resolves the fault at addr; false means try again (EAGAIN).
func (s *UffdSession) fill(addr uint64) bool {
	for _, r := range s.regions {
		if addr < r.Base || addr >= r.Base+r.Size {
			continue
		}
		page := (addr - r.Base) &^ (r.PageSize - 1)
		off := r.Offset + page
		ok := s.copy(r.Base+page, off, r.PageSize, true)
		if ok && s.recording {
			s.mu.Lock()
			s.record = append(s.record, off)
			s.mu.Unlock()
		}
		return ok
	}
	return true // not guest memory: nothing we can do; the VM will fault elsewhere
}

func zero(b []byte) bool {
	for i := 0; i+8 <= len(b); i += 8 {
		if *(*uint64)(unsafe.Pointer(&b[i])) != 0 { //nolint:gosec // reads 8 bytes inside b (i+8 <= len(b))
			return false
		}
	}
	return true
}

// copy installs length bytes at dst from the snapshot at off; false on EAGAIN.
func (s *UffdSession) copy(dst, off, length uint64, fault bool) bool {
	return s.copyMode(dst, off, length, zero(s.p.mem[off:off+length]), 0, fault)
}

func (s *UffdSession) copyMode(dst, off, length uint64, isZero bool, mode uint64, fault bool) bool {
	var err error
	if isZero {
		z := struct {
			Start, Len, Mode uint64
			Zeropage         int64
		}{dst, length, mode, 0}
		_, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(s.uffd), uffdioZeropage, uintptr(unsafe.Pointer(&z))) //nolint:gosec // UFFDIO_ZEROPAGE takes a pointer to its argument struct
		if e != 0 {
			err = e
		} else if fault {
			s.Zero.Add(1)
		} else {
			s.Prefetched.Add(int64(length / 4096)) //nolint:gosec // a copy is at most 256 pages
		}
	} else {
		src := s.p.mem[off : off+length]
		c := struct {
			Dst, Src, Len, Mode uint64
			Copy                int64
		}{dst, uint64(uintptr(unsafe.Pointer(&src[0]))), length, mode, 0} //nolint:gosec // UFFDIO_COPY reads from this address; src stays referenced until the ioctl returns
		_, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(s.uffd), uffdioCopy, uintptr(unsafe.Pointer(&c))) //nolint:gosec // UFFDIO_COPY takes a pointer to its argument struct
		if e != 0 {
			err = e
		} else if fault {
			s.Faults.Add(1)
		} else {
			s.Prefetched.Add(int64(length / 4096)) //nolint:gosec // a copy is at most 256 pages
		}
	}
	switch {
	case err == nil, errors.Is(err, unix.EEXIST):
		return true
	case errors.Is(err, unix.EAGAIN):
		return false
	default:
		// ENOENT/ESRCH: the VM is gone.
		return true
	}
}

type prefetchRun struct {
	off, length uint64
	isZero      bool
}

// PrefetchPlan holds pre-coalesced, pre-classified snapshot page runs so each
// restore copies them without sorting or scanning pages for zeros.
type PrefetchPlan struct {
	runs  []prefetchRun
	pages int
}

// Pages returns the number of pages in the plan.
func (p *PrefetchPlan) Pages() int {
	if p == nil {
		return 0
	}
	return p.pages
}

// CompilePrefetch deduplicates offsets, pre-classifies zero pages against the
// snapshot memory, and merges adjacent pages of the same kind into runs of up
// to 256 pages (1 MiB). When window > 0, offsets are sorted and coalesced
// within consecutive windows of that many pages so early-faulted pages are
// still prefetched first while cutting the UFFDIO_COPY ioctl count; window == 0
// sorts the whole list.
func (p *PageServer) CompilePrefetch(offsets []uint64, pageSize uint64, window int) *PrefetchPlan {
	if len(offsets) == 0 || pageSize == 0 {
		return nil
	}
	memLen := uint64(len(p.mem))
	seen := make(map[uint64]struct{}, len(offsets))
	uniq := make([]uint64, 0, len(offsets))
	for _, off := range offsets {
		if memLen < pageSize || off > memLen-pageSize {
			continue
		}
		if _, ok := seen[off]; ok {
			continue
		}
		seen[off] = struct{}{}
		uniq = append(uniq, off)
	}
	if len(uniq) == 0 {
		return nil
	}
	if window <= 0 || window >= len(uniq) {
		slices.Sort(uniq)
	} else if window > 1 {
		for start := 0; start < len(uniq); start += window {
			end := min(start+window, len(uniq))
			slices.Sort(uniq[start:end])
		}
	}
	isZero := make([]bool, len(uniq))
	for i, off := range uniq {
		isZero[i] = zero(p.mem[off : off+pageSize])
	}
	runs := make([]prefetchRun, 0, len(uniq)/4+1)
	for i := 0; i < len(uniq); {
		j := i + 1
		for j < len(uniq) && uniq[j] == uniq[j-1]+pageSize && isZero[j] == isZero[i] && j-i < 256 {
			j++
		}
		runs = append(runs, prefetchRun{off: uniq[i], length: uint64(j-i) * pageSize, isZero: isZero[i]}) //nolint:gosec // j > i
		i = j
	}
	return &PrefetchPlan{runs: runs, pages: len(uniq)}
}

// Runs returns the number of coalesced UFFDIO_COPY/ZEROPAGE calls in the plan.
func (p *PrefetchPlan) Runs() int {
	if p == nil {
		return 0
	}
	return len(p.runs)
}

// Prefetch copies the pages at the given snapshot offsets ahead of any
// fault (a working set recorded on an earlier restore), merging runs of
// adjacent pages into one copy. It runs beside the fault loop.
func (s *UffdSession) Prefetch(offsets []uint64, pageSize uint64) {
	s.PrefetchPlan(s.p.CompilePrefetch(offsets, pageSize, 0), false)
}

// PrefetchPlan installs every run in plan into the microVM's guest memory.
// When dontWake is true (before the vCPUs are resumed), UFFDIO_COPY_MODE_DONTWAKE
// skips kernel waitqueue wakeups. It returns early once the session ends.
func (s *UffdSession) PrefetchPlan(plan *PrefetchPlan, dontWake bool) {
	if plan == nil || len(plan.runs) == 0 {
		return
	}
	var mode uint64
	if dontWake {
		mode = uffdioModeDontwake
	}
	for _, run := range plan.runs {
		select {
		case <-s.stop:
			return
		default:
		}
		for _, r := range s.regions {
			if run.off >= r.Offset && run.off+run.length <= r.Offset+r.Size {
				for {
					s.uffdMu.RLock()
					if s.uffd < 0 { // the microVM is gone
						s.uffdMu.RUnlock()
						return
					}
					copied := s.copyMode(r.Base+(run.off-r.Offset), run.off, run.length, run.isZero, mode, false)
					s.uffdMu.RUnlock()
					if copied {
						break
					}
					select {
					case <-s.stop:
						return
					default:
					}
					time.Sleep(100 * time.Microsecond)
				}
				break
			}
		}
	}
}
