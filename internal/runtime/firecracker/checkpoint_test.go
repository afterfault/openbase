// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package firecracker

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

func randBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func randInt(t *testing.T, n int) int {
	t.Helper()
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		t.Fatal(err)
	}
	return int(v.Int64())
}

// tmpfsDir is a directory on tmpfs, or "" when the host has none.
func tmpfsDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/dev/shm", "obfc-test")
	if err != nil {
		return ""
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// TestFillHoles completes random diff files against a brute-force
// reference: the base with each written page laid over it. Written pages
// include runs, the first and last page, and pages of zeros over non-zero
// base pages. Directories: the test's (a disk), tmpfs, and the two mixed,
// where copy_file_range cannot cross filesystems.
func TestFillHoles(t *testing.T) {
	disk := t.TempDir()
	dirs := [][2]string{{disk, disk}}
	if shm := tmpfsDir(t); shm != "" {
		dirs = append(dirs, [2]string{shm, shm}, [2]string{disk, shm}, [2]string{shm, disk})
	}
	for _, d := range dirs {
		for round := range 25 {
			pages := 1 + randInt(t, 600)
			size := pages * pageSize
			base := randBytes(t, size)
			want := bytes.Clone(base)
			imagePath := filepath.Join(d[0], "image")
			if err := os.WriteFile(imagePath, base, 0o600); err != nil {
				t.Fatal(err)
			}
			mem := filepath.Join(d[1], "mem")
			f, err := os.Create(mem)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Truncate(int64(size)); err != nil {
				t.Fatal(err)
			}
			written := map[int]bool{}
			write := func(p int, b []byte) {
				if _, err := f.WriteAt(b, int64(p*pageSize)); err != nil {
					t.Fatal(err)
				}
				copy(want[p*pageSize:], b)
				written[p] = true
			}
			switch round % 5 {
			case 0: // nothing written
			case 1: // everything written
				for p := range pages {
					write(p, randBytes(t, pageSize))
				}
			default:
				for range randInt(t, pages+1) {
					p, run := randInt(t, pages), 1+randInt(t, 8)
					for q := p; q < min(pages, p+run); q++ {
						if randInt(t, 4) == 0 {
							write(q, make([]byte, pageSize))
						} else {
							write(q, randBytes(t, pageSize))
						}
					}
				}
				write(0, randBytes(t, pageSize))
				write(pages-1, make([]byte, pageSize))
			}
			_ = f.Close()
			image, err := os.Open(imagePath)
			if err != nil {
				t.Fatal(err)
			}
			n, err := fillHoles(mem, image)
			_ = image.Close()
			if err != nil {
				t.Fatalf("%v round %d: %v", d, round, err)
			}
			got, _ := os.ReadFile(mem)
			if !bytes.Equal(got, want) {
				t.Fatalf("%v round %d (%d pages): merged file differs from the reference", d, round, pages)
			}
			if n != int64(len(written)*pageSize) {
				t.Fatalf("%v round %d: written %d, want %d", d, round, n, len(written)*pageSize)
			}
		}
	}
}

func TestFillHolesRefusesAMismatchedBase(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "image"), make([]byte, 2*pageSize), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mem"), make([]byte, 3*pageSize), 0o600); err != nil {
		t.Fatal(err)
	}
	image, _ := os.Open(filepath.Join(dir, "image"))
	defer image.Close() //nolint:errcheck // read-only
	if _, err := fillHoles(filepath.Join(dir, "mem"), image); err == nil {
		t.Fatal("a diff longer than its base was completed")
	}
}

func TestExactHoles(t *testing.T) {
	for _, dir := range []string{t.TempDir(), tmpfsDir(t)} {
		if dir == "" {
			continue
		}
		if err := exactHoles(dir); err != nil {
			t.Errorf("%s: %v", dir, err)
		}
		t.Logf("exact holes in %s", dir)
		if ents, _ := os.ReadDir(dir); len(ents) != 0 {
			t.Errorf("%s: the probe left %d files", dir, len(ents))
		}
	}
}

func TestHasRoom(t *testing.T) {
	dir := t.TempDir()
	if err := hasRoom(dir, 1<<20); err != nil {
		t.Fatal(err)
	}
	if err := hasRoom(dir, 1<<62); err == nil || !strings.Contains(err.Error(), dir) {
		t.Fatalf("an exabyte checkpoint fits: %v", err)
	}
}

func TestSameBoot(t *testing.T) {
	dir := t.TempDir()
	if !sameBoot(dir) {
		t.Fatal("a checkpoint without a boot record (synced, from before) was refused")
	}
	if err := writeBoot(dir); err != nil {
		t.Fatal(err)
	}
	if !sameBoot(dir) {
		t.Fatal("a checkpoint from this boot was refused")
	}
	if err := os.WriteFile(filepath.Join(dir, bootFile), []byte("00000000-0000-0000-0000-000000000000"), 0o600); err != nil {
		t.Fatal(err)
	}
	if sameBoot(dir) {
		t.Fatal("a checkpoint from another boot was accepted")
	}
}

// fakeVM stands in for Firecracker: guest memory, its dirty page log, pause
// state and /snapshot/create, which writes a full or a diff snapshot. A
// failing snapshot loses the dirty log, as Firecracker 1.18 may.
type fakeVM struct {
	t        *testing.T
	mu       sync.Mutex
	mem      []byte
	dirty    map[int]bool
	paused   bool
	failNext bool
	requests []map[string]any
}

func (f *fakeVM) write(p int, b []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.paused {
		f.t.Fatal("the guest wrote while paused")
	}
	copy(f.mem[p*pageSize:(p+1)*pageSize], b)
	f.dirty[p] = true
}

func (f *fakeVM) now() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return bytes.Clone(f.mem)
}

func (f *fakeVM) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.requests = append(f.requests, body)
	fail := func(msg string) { http.Error(w, msg, http.StatusBadRequest) }
	switch r.URL.Path {
	case "/vm":
		f.paused = body["state"] == "Paused"
	case "/snapshot/create":
		if !f.paused {
			fail("not paused")
			return
		}
		mem := body["mem_file_path"].(string)
		if err := os.WriteFile(body["snapshot_path"].(string), []byte("state"), 0o600); err != nil {
			fail(err.Error())
			return
		}
		if f.failNext {
			f.failNext = false
			f.dirty = map[int]bool{}
			_ = os.WriteFile(mem, []byte("partial"), 0o600)
			fail("disk full")
			return
		}
		if body["snapshot_type"] == "Full" {
			if err := os.WriteFile(mem, f.mem, 0o600); err != nil {
				fail(err.Error())
				return
			}
		} else {
			out, err := os.Create(mem) // #nosec G304 -- test
			if err != nil {
				fail(err.Error())
				return
			}
			_ = out.Truncate(int64(len(f.mem)))
			for p := range f.dirty {
				_, _ = out.WriteAt(f.mem[p*pageSize:(p+1)*pageSize], int64(p*pageSize))
			}
			_ = out.Close()
		}
		f.dirty = map[int]bool{}
	}
	w.WriteHeader(http.StatusNoContent)
}

// fakeDriver is a driver whose base snapshot has pages of random memory and
// one microVM, restored from it, whose Firecracker is a fakeVM.
func fakeDriver(t *testing.T, pages int, mut func(*Config)) (*Driver, *vm, *fakeVM) {
	t.Helper()
	snap := filepath.Join(t.TempDir(), "snap")
	if err := os.MkdirAll(snap, 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(testBase())
	base := randBytes(t, pages*pageSize)
	if err := os.WriteFile(filepath.Join(snap, "base.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snap, "mem.snap"), base, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Dir: stateDir(t), Binary: "/usr/bin/firecracker", Snapshot: snap, Bridge: "fcbr0",
		Subnet: netip.MustParsePrefix("10.210.0.0/16"), CheckpointTTL: time.Hour}
	if mut != nil {
		mut(&cfg)
	}
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	fv := &fakeVM{t: t, mem: bytes.Clone(base), dirty: map[int]bool{}}
	sock := filepath.Join(shortDir(t), "api.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(fv.serve), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	v := &vm{id: "fc-" + randHex(8), m: &Machine{API: NewClient(sock)}}
	d.vms[v.id] = v
	d.setImage(v, d.openImage(snap))
	return d, v, fv
}

func checkpointMem(t *testing.T, d *Driver, snap string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(d.cfg.checkpoints(), snap, "mem.snap"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestDiffCheckpoints runs a chain of diff checkpoints against a fake
// Firecracker: each is the guest's memory at the moment it paused, though
// Firecracker wrote only the dirty pages, also after earlier checkpoints are
// deleted. After a failed snapshot, which may lose the dirty log, the next
// checkpoint is full and still exact.
func TestDiffCheckpoints(t *testing.T) {
	const pages = 256
	d, v, fv := fakeDriver(t, pages, nil)
	if !d.diff {
		t.Fatal("diff checkpoints are off on a filesystem with exact holes")
	}
	ctx := context.Background()
	check := func(snap string, wantDiff bool, dirty int, want []byte) {
		t.Helper()
		if !bytes.Equal(checkpointMem(t, d, snap), want) {
			t.Fatalf("checkpoint %s is not the guest's memory when it paused", snap)
		}
		if v.last.diff != wantDiff {
			t.Fatalf("checkpoint %s: diff = %v, want %v", snap, v.last.diff, wantDiff)
		}
		if wantDiff && v.last.written != int64(dirty*pageSize) {
			t.Fatalf("checkpoint %s: Firecracker wrote %d bytes, want %d", snap, v.last.written, dirty*pageSize)
		}
		if !sameBoot(filepath.Join(d.cfg.checkpoints(), snap)) {
			t.Fatalf("checkpoint %s has no record of this boot", snap)
		}
	}
	fv.write(0, randBytes(t, pageSize))
	fv.write(7, make([]byte, pageSize))
	fv.write(pages-1, randBytes(t, pageSize))
	want := fv.now()
	cp1, err := d.Checkpoint(ctx, v.id)
	if err != nil {
		t.Fatal(err)
	}
	check(cp1, true, 3, want)
	// The guest goes on after the checkpoint; the next one starts from cp1.
	for p := 100; p < 140; p++ {
		fv.write(p, randBytes(t, pageSize))
	}
	fv.write(0, make([]byte, pageSize))
	want = fv.now()
	cp2, err := d.Checkpoint(ctx, v.id)
	if err != nil {
		t.Fatal(err)
	}
	check(cp2, true, 41, want)
	if fv.paused {
		t.Fatal("the source was left paused")
	}
	// Deleting the checkpoints does not break the chain: the image is open.
	for _, cp := range []string{cp1, cp2} {
		if err := d.DeleteSnapshot(ctx, cp); err != nil {
			t.Fatal(err)
		}
	}
	fv.write(3, randBytes(t, pageSize))
	want = fv.now()
	cp3, err := d.Checkpoint(ctx, v.id)
	if err != nil {
		t.Fatal(err)
	}
	check(cp3, true, 1, want)

	// A failed snapshot leaves nothing behind and loses the dirty log.
	fv.write(50, randBytes(t, pageSize))
	fv.mu.Lock()
	fv.failNext = true
	fv.mu.Unlock()
	if _, err := d.Checkpoint(ctx, v.id); err == nil {
		t.Fatal("a failed snapshot made a checkpoint")
	}
	if ents, _ := os.ReadDir(d.cfg.checkpoints()); len(ents) != 1 {
		t.Fatalf("checkpoints after the failure: %d, want only cp3", len(ents))
	}
	if fv.paused {
		t.Fatal("the source was left paused after a failed snapshot")
	}
	// Page 50 is no longer in the dirty log; a diff would miss it.
	fv.write(51, randBytes(t, pageSize))
	want = fv.now()
	cp4, err := d.Checkpoint(ctx, v.id)
	if err != nil {
		t.Fatal(err)
	}
	check(cp4, false, 0, want)
	// And the chain starts again from the full one.
	fv.write(52, randBytes(t, pageSize))
	want = fv.now()
	cp5, err := d.Checkpoint(ctx, v.id)
	if err != nil {
		t.Fatal(err)
	}
	check(cp5, true, 1, want)

	// The source's files are never synced; every snapshot was paused.
	fv.mu.Lock()
	for _, r := range fv.requests {
		if _, ok := r["snapshot_type"]; ok && r["sync_snapshot_files"] != false {
			t.Errorf("snapshot request %v syncs", r)
		}
	}
	fv.mu.Unlock()

	// A paused source stays paused.
	if err := d.Pause(ctx, v.id); err != nil {
		t.Fatal(err)
	}
	cp6, err := d.Checkpoint(ctx, v.id)
	if err != nil {
		t.Fatal(err)
	}
	check(cp6, true, 0, fv.now())
	if !fv.paused {
		t.Fatal("a paused source was resumed by its checkpoint")
	}

	// Removing the microVM closes its image.
	img := v.image
	v.m = nil // no process to kill
	d.drop(v)
	if v.image != nil || img.Close() == nil {
		t.Fatal("the removed microVM's image is still open")
	}
}

// TestFullCheckpoints: with diff checkpoints off, every checkpoint is full
// and no image is kept; the old synced snapshot is still available to tests.
func TestFullCheckpoints(t *testing.T) {
	d, v, fv := fakeDriver(t, 16, func(c *Config) { c.FullCheckpoints, c.syncCheckpoints = true, true })
	if d.diff || v.image != nil {
		t.Fatal("full checkpoints keep an image")
	}
	fv.write(2, randBytes(t, pageSize))
	cp, err := d.Checkpoint(context.Background(), v.id)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(checkpointMem(t, d, cp), fv.now()) || v.last.diff {
		t.Fatal("full checkpoint is not the guest's memory")
	}
	fv.mu.Lock()
	defer fv.mu.Unlock()
	for _, r := range fv.requests {
		if r["snapshot_type"] != nil && (r["snapshot_type"] != "Full" || r["sync_snapshot_files"] != true) {
			t.Errorf("request %v", r)
		}
	}
}

// TestCheckpointDir: checkpoints go to CheckpointDir, a checkpoint that
// would not fit there is refused before the source pauses, and Restore
// refuses one written before the host restarted.
func TestCheckpointDir(t *testing.T) {
	cpDir := filepath.Join(t.TempDir(), "cp")
	d, v, fv := fakeDriver(t, 16, func(c *Config) { c.CheckpointDir = cpDir })
	cp, err := d.Checkpoint(context.Background(), v.id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cpDir, cp, "mem.snap")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cpDir, cp, bootFile), []byte("another boot"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Restore(context.Background(), cp, "s"); !errors.Is(err, contract.ErrNotFound) || !strings.Contains(err.Error(), "restarted") {
		t.Fatalf("restore of a checkpoint from another boot: %v", err)
	}

	// Guest memory as large as a sparse file allows: no room for it.
	if err := os.Truncate(filepath.Join(d.cfg.Snapshot, "mem.snap"), 1<<43); err != nil {
		t.Skip(err)
	}
	fv.mu.Lock()
	n := len(fv.requests)
	fv.mu.Unlock()
	if _, err := d.Checkpoint(context.Background(), v.id); err == nil || !strings.Contains(err.Error(), "no room") {
		t.Fatalf("checkpoint without room: %v", err)
	}
	fv.mu.Lock()
	defer fv.mu.Unlock()
	if len(fv.requests) != n {
		t.Fatal("the source was paused for a checkpoint that cannot fit")
	}
}
