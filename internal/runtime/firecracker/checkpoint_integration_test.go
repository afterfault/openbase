// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux && integration

package firecracker

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestDiffCheckpointMatchesGuestMemoryOnKVM checks the dirty page log that
// diff checkpoints rely on, against a real guest, for both memory backends.
// With the vCPUs stopped it takes a diff snapshot, completes it from the
// microVM's image, and compares it byte for byte with the guest's memory as
// it is right then, read from the Firecracker process. Three rounds, with the
// browser working in between (a sign-in over the network, storage, 32 MiB of
// new JavaScript memory). The first is the first diff since the restore.
// The next two each continue from the last completed diff, as Checkpoint
// does.
//
// The reference is the guest's memory, not a second snapshot. Every
// snapshot Firecracker creates writes to guest memory itself: the vsock
// device queues a transport reset event, which changes its event queue. So a
// full snapshot taken after the diff in the same pause holds one more event
// than the diff. To show the memory read sees what Firecracker dumps, the
// first round takes that full snapshot too and compares it with a second
// read made right after it, and it logs the pages the extra snapshot
// changed.
func TestDiffCheckpointMatchesGuestMemoryOnKVM(t *testing.T) {
	for _, uffd := range []bool{false, true} {
		t.Run(map[bool]string{false: "file", true: "uffd"}[uffd], func(t *testing.T) {
			d, ctx := kvmDriverWith(t, func(c *Config) { c.Uffd, c.FullCheckpoints = uffd, false })
			if !d.diff {
				t.Fatal("diff checkpoints are off")
			}
			src, token := startSession(ctx, t, d)
			page := pageCDP(ctx, t, src.AgentURL, token)
			if _, err := page.call(ctx, "Page.navigate", map[string]any{"url": "http://127.0.0.1:8080/"}); err != nil {
				t.Fatal(err)
			}
			waitEval(ctx, t, page, `document.readyState === "complete" && typeof login === "function"`, "true")
			v, err := d.get(src.ID)
			if err != nil {
				t.Fatal(err)
			}
			info, err := v.image.Stat()
			if err != nil {
				t.Fatal(err)
			}
			size := info.Size()
			addr, err := guestMapping(v.m.Pid(), size, info)
			if err != nil {
				t.Fatal(err)
			}
			for round := range 3 {
				page.eval(ctx, t, fmt.Sprintf(`login("round%d").then(() => {
					localStorage.setItem("round", "%d");
					const a = new Uint8Array(32 << 20);
					for (let i = 0; i < a.length; i += 4096) a[i] = (i >> 12) & 255 || 1;
					(window.keep = window.keep || []).push(a);
					return "ok";
				})`, round, round))
				diffRound(ctx, t, d, v, addr, size, round)
			}
			if st := appState(ctx, t, page); st.Who != "user:round2" {
				t.Fatalf("source after the rounds: %+v", st)
			}
		})
	}
}

// guestMapping finds guest memory in a Firecracker process: the one mapping
// exactly as long as guest memory that either maps the file image (the
// file backend; its /proc map_files entry is the same file) or is
// registered with userfaultfd (the uffd backend, "um" in its VmFlags). A
// guest under 3 GiB has a single region at guest address 0, so an offset in
// it is a guest address and an offset in a memory file.
func guestMapping(pid int, size int64, image os.FileInfo) (uintptr, error) {
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	f, err := os.Open(filepath.Join(proc, "smaps")) // #nosec G304 -- a /proc path
	if err != nil {
		return 0, err
	}
	defer f.Close() //nolint:errcheck // read-only
	var found []uintptr
	var start uintptr
	var rng string
	var fits, mapsImage bool
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		fs := strings.Fields(line)
		if len(fs) == 0 {
			continue
		}
		if lo, hi, ok := strings.Cut(fs[0], "-"); ok && !strings.HasSuffix(fs[0], ":") {
			a, err1 := strconv.ParseUint(lo, 16, 64)
			b, err2 := strconv.ParseUint(hi, 16, 64)
			if err1 != nil || err2 != nil {
				continue
			}
			start, rng = uintptr(a), fs[0]
			fits = int64(b-a) == size //nolint:gosec // the length of one mapping
			mapsImage = false
			if fits && len(fs) >= 6 {
				if st, err := os.Stat(filepath.Join(proc, "map_files", rng)); err == nil && os.SameFile(st, image) {
					mapsImage = true
				}
			}
			continue
		}
		if fs[0] == "VmFlags:" && fits {
			uffd := false
			for _, fl := range fs[1:] {
				uffd = uffd || fl == "um"
			}
			if mapsImage || uffd {
				found = append(found, start)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	if len(found) != 1 {
		return 0, fmt.Errorf("firecracker %d: %d mappings of %d bytes map its memory file or are uffd-registered, want exactly one", pid, len(found), size)
	}
	return found[0], nil
}

// diffRound takes one diff checkpoint of v by hand and checks it. With the
// vCPUs stopped it writes the diff, completes it from v's image, and
// compares it with the guest's memory read from the Firecracker process,
// streamed, so no copy of guest memory is written. The first round also
// takes a full snapshot in the same pause. That snapshot must equal guest
// memory read right after it, which shows the read sees what Firecracker
// dumps, and the round logs the pages creating it changed. The files go in a
// directory of their own under the checkpoint directory, removed when the
// round ends, failed or not.
func diffRound(ctx context.Context, t *testing.T, d *Driver, v *vm, addr uintptr, size int64, round int) {
	t.Helper()
	withFull := round == 0
	need := size + 1<<20
	if withFull {
		need *= 2
	}
	if err := hasRoom(d.cfg.checkpoints(), need); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(d.cfg.checkpoints(), "cmp")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	diffMem, fullMem := filepath.Join(dir, "diff.mem"), filepath.Join(dir, "full.mem")
	var (
		took              time.Duration
		written           int64
		differ, fullDiffs []int64
		changed           []int64
	)
	pid := v.m.Pid()
	paused := func() error {
		t0 := time.Now()
		if err := v.m.CreateSnapshot(ctx, SnapshotRequest{State: filepath.Join(dir, "diff.vm"), Mem: diffMem, Diff: true}); err != nil {
			return err
		}
		took = time.Since(t0)
		var err error
		if written, err = fillHoles(diffMem, v.image); err != nil {
			return err
		}
		if differ, err = compareGuest(pid, addr, size, diffMem); err != nil {
			return err
		}
		// The next round continues from the last snapshot, which cleared
		// the dirty log: this diff, or the full one in the first round (as
		// after a failed checkpoint).
		next := diffMem
		if withFull {
			if err := v.m.CreateSnapshot(ctx, SnapshotRequest{State: filepath.Join(dir, "full.vm"), Mem: fullMem}); err != nil {
				return err
			}
			if fullDiffs, err = compareGuest(pid, addr, size, fullMem); err != nil {
				return err
			}
			if changed, err = differingPages(diffMem, fullMem); err != nil {
				return err
			}
			next = fullMem
		}
		d.setImageLocked(v, d.openFile(next))
		return nil
	}
	v.op.Lock()
	err = v.m.Pause(ctx)
	if err == nil {
		err = paused()
		err = errors.Join(err, v.m.Resume(context.WithoutCancel(ctx)))
	}
	v.op.Unlock()
	if err != nil {
		t.Fatalf("round %d: %v", round, err)
	}
	if withFull {
		if len(fullDiffs) != 0 {
			t.Fatalf("round %d: the full snapshot differs from guest memory read right after it at %s, so the read is not a valid reference", round, offsets(fullDiffs))
		}
		// The diff matched guest memory before the full snapshot (checked
		// below), so these are the pages creating the full one changed.
		t.Logf("round %d: creating the full snapshot changed %d guest pages, at %s", round, len(changed), offsets(changed))
	}
	t.Logf("round %d: the diff wrote %.1f MiB in %v; %d pages differ from guest memory", round,
		float64(written)/(1<<20), took.Round(time.Millisecond), len(differ))
	if len(differ) != 0 {
		t.Fatalf("round %d: the completed diff differs from guest memory at %s", round, offsets(differ))
	}
}

// compareGuest compares size bytes of guest memory at addr in process pid
// with the file at path, page by page, in 4 MiB chunks, and returns the
// offsets of the pages that differ. process_vm_readv lets a uffd-backed page
// fault in through the page server, as Firecracker's own dump does.
func compareGuest(pid int, addr uintptr, size int64, path string) ([]int64, error) {
	f, err := os.Open(path) // #nosec G304 -- test files
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() != size {
		return nil, fmt.Errorf("%s is %d bytes, want %d", path, st.Size(), size)
	}
	var out []int64
	mem, file := make([]byte, 4<<20), make([]byte, 4<<20)
	for off := int64(0); off < size; {
		n := min(int64(len(mem)), size-off)
		local := []unix.Iovec{{Base: &mem[0]}}
		local[0].SetLen(int(n))
		remote := []unix.RemoteIovec{{Base: addr + uintptr(off), Len: int(n)}}
		got, err := unix.ProcessVMReadv(pid, local, remote, 0)
		if err != nil {
			return nil, fmt.Errorf("process_vm_readv at guest %#x: %w", off, err)
		}
		if got <= 0 || got%pageSize != 0 && off+int64(got) != size {
			return nil, fmt.Errorf("process_vm_readv at guest %#x read %d bytes", off, got)
		}
		if _, err := f.ReadAt(file[:got], off); err != nil {
			return nil, err
		}
		for p := 0; p < got; p += pageSize {
			if !bytes.Equal(mem[p:min(p+pageSize, got)], file[p:min(p+pageSize, got)]) {
				out = append(out, off+int64(p))
			}
		}
		off += int64(got)
	}
	return out, nil
}

// differingPages compares two memory files page by page and returns the
// offsets of the pages that differ.
func differingPages(a, b string) ([]int64, error) {
	fa, err := os.Open(a) // #nosec G304 -- test files
	if err != nil {
		return nil, err
	}
	defer fa.Close()      //nolint:errcheck // read-only
	fb, err := os.Open(b) // #nosec G304 -- test files
	if err != nil {
		return nil, err
	}
	defer fb.Close() //nolint:errcheck // read-only
	sa, _ := fa.Stat()
	sb, _ := fb.Stat()
	if sa.Size() != sb.Size() {
		return nil, fmt.Errorf("sizes %d and %d", sa.Size(), sb.Size())
	}
	var out []int64
	ba, bb := make([]byte, 1<<20), make([]byte, 1<<20)
	for off := int64(0); off < sa.Size(); off += int64(len(ba)) {
		na, err := fa.ReadAt(ba, off)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if _, err := fb.ReadAt(bb[:na], off); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		for p := 0; p < na; p += pageSize {
			if !bytes.Equal(ba[p:min(p+pageSize, na)], bb[p:min(p+pageSize, na)]) {
				out = append(out, off+int64(p))
			}
		}
	}
	return out, nil
}

// offsets lists up to eight page offsets.
func offsets(pages []int64) string {
	var b strings.Builder
	for i, p := range pages {
		if i == 8 {
			fmt.Fprintf(&b, " and %d more", len(pages)-8)
			break
		}
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%#x", p)
	}
	if b.Len() == 0 {
		return "none"
	}
	return b.String()
}
