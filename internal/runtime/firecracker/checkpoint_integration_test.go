// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux && integration

package firecracker

import (
	"bufio"
	"bytes"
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

	"github.com/afterfault/openbase/internal/safefile"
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
				dir, err := os.MkdirTemp(d.cfg.checkpoints(), "cmp")
				if err != nil {
					t.Fatal(err)
				}
				diffMem, live := filepath.Join(dir, "diff.mem"), filepath.Join(dir, "live.mem")
				fullMem, liveAfter := filepath.Join(dir, "full.mem"), filepath.Join(dir, "live-after-full.mem")
				withFull := round == 0
				v.op.Lock()
				if err := v.m.Pause(ctx); err != nil {
					v.op.Unlock()
					t.Fatal(err)
				}
				t0 := time.Now()
				err = v.m.CreateSnapshot(ctx, SnapshotRequest{State: filepath.Join(dir, "diff.vm"), Mem: diffMem, Diff: true})
				took := time.Since(t0)
				if err == nil {
					err = readGuest(v.m.Pid(), addr, size, live)
				}
				if err == nil && withFull {
					err = v.m.CreateSnapshot(ctx, SnapshotRequest{State: filepath.Join(dir, "full.vm"), Mem: fullMem})
					if err == nil {
						err = readGuest(v.m.Pid(), addr, size, liveAfter)
					}
				}
				err = errors.Join(err, v.m.Resume(ctx))
				var written int64
				if err == nil {
					written, err = fillHoles(diffMem, v.image)
				}
				// The next round continues from the last snapshot, which
				// cleared the dirty log: the full one in the first round,
				// as after a failed checkpoint, else this diff.
				next := diffMem
				if withFull {
					next = fullMem
				}
				d.setImageLocked(v, d.openFile(next))
				v.op.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				if withFull {
					same, err := differingPages(fullMem, liveAfter)
					if err != nil {
						t.Fatal(err)
					}
					if len(same) != 0 {
						t.Fatalf("round %d: the full snapshot differs from guest memory read right after it at %s, so the read is not a valid reference", round, offsets(same))
					}
					changed, err := differingPages(live, liveAfter)
					if err != nil {
						t.Fatal(err)
					}
					t.Logf("round %d: creating the full snapshot changed %d guest pages, at %s", round, len(changed), offsets(changed))
				}
				differ, err := differingPages(diffMem, live)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("round %d: the diff wrote %.1f MiB in %v; %d pages differ from guest memory", round,
					float64(written)/(1<<20), took.Round(time.Millisecond), len(differ))
				if len(differ) != 0 {
					t.Fatalf("round %d: the completed diff differs from guest memory at %s", round, offsets(differ))
				}
				_ = os.RemoveAll(dir)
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

// readGuest copies size bytes of guest memory at addr in process pid to a
// new file at path. process_vm_readv lets a uffd-backed page fault in
// through the page server, as Firecracker's own dump does.
func readGuest(pid int, addr uintptr, size int64, path string) error {
	out, err := safefile.CreateFile(path, 0o600)
	if err != nil {
		return err
	}
	buf := make([]byte, 4<<20)
	for off := int64(0); off < size; {
		n := min(int64(len(buf)), size-off)
		local := []unix.Iovec{{Base: &buf[0]}}
		local[0].SetLen(int(n))
		remote := []unix.RemoteIovec{{Base: addr + uintptr(off), Len: int(n)}}
		got, err := unix.ProcessVMReadv(pid, local, remote, 0)
		if err != nil {
			_ = out.Close()
			return fmt.Errorf("process_vm_readv at guest %#x: %w", off, err)
		}
		if got <= 0 {
			_ = out.Close()
			return fmt.Errorf("process_vm_readv at guest %#x read %d bytes", off, got)
		}
		if _, err := out.WriteAt(buf[:got], off); err != nil {
			_ = out.Close()
			return err
		}
		off += int64(got)
	}
	return out.Close()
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
