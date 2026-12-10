// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux && integration

package firecracker

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestDiffCheckpointMatchesFullOnKVM checks the dirty page log that diff
// checkpoints rely on, against a real guest, for both memory backends. With
// the vCPUs stopped it takes a diff snapshot and then a full one; the diff,
// completed from the microVM's image, must equal the full snapshot byte for
// byte. Three rounds in a row, each continuing from the last completed diff,
// with the browser working in between: a sign-in over the network, storage,
// and 32 MiB of new JavaScript memory.
func TestDiffCheckpointMatchesFullOnKVM(t *testing.T) {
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
				diffMem, fullMem := filepath.Join(dir, "diff.mem"), filepath.Join(dir, "full.mem")
				v.op.Lock()
				if err := v.m.Pause(ctx); err != nil {
					v.op.Unlock()
					t.Fatal(err)
				}
				t0 := time.Now()
				derr := v.m.CreateSnapshot(ctx, SnapshotRequest{State: filepath.Join(dir, "diff.vm"), Mem: diffMem, Diff: true})
				took := time.Since(t0)
				ferr := v.m.CreateSnapshot(ctx, SnapshotRequest{State: filepath.Join(dir, "full.vm"), Mem: fullMem})
				rerr := v.m.Resume(ctx)
				var written int64
				if derr == nil {
					written, derr = fillHoles(diffMem, v.image)
				}
				// The next round continues from this diff, as Checkpoint would.
				d.setImageLocked(v, d.openFile(diffMem))
				v.op.Unlock()
				if err := errors.Join(derr, ferr, rerr); err != nil {
					t.Fatal(err)
				}
				pages, first, err := differingPages(diffMem, fullMem)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("round %d: the diff wrote %.1f MiB in %v; %d pages differ from the full snapshot", round,
					float64(written)/(1<<20), took.Round(time.Millisecond), pages)
				if pages != 0 {
					t.Fatalf("round %d: the completed diff differs from the full snapshot in %d pages, first at offset %#x", round, pages, first)
				}
				_ = os.RemoveAll(dir)
			}
			if st := appState(ctx, t, page); st.Who != "user:round2" {
				t.Fatalf("source after the rounds: %+v", st)
			}
		})
	}
}

// differingPages compares two memory files page by page.
func differingPages(a, b string) (n int, first int64, err error) {
	fa, err := os.Open(a) // #nosec G304 -- test files
	if err != nil {
		return 0, 0, err
	}
	defer fa.Close()      //nolint:errcheck // read-only
	fb, err := os.Open(b) // #nosec G304 -- test files
	if err != nil {
		return 0, 0, err
	}
	defer fb.Close() //nolint:errcheck // read-only
	sa, _ := fa.Stat()
	sb, _ := fb.Stat()
	if sa.Size() != sb.Size() {
		return 0, 0, fmt.Errorf("sizes %d and %d", sa.Size(), sb.Size())
	}
	first = -1
	ba, bb := make([]byte, 1<<20), make([]byte, 1<<20)
	for off := int64(0); off < sa.Size(); off += int64(len(ba)) {
		na, err := fa.ReadAt(ba, off)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, 0, err
		}
		if _, err := fb.ReadAt(bb[:na], off); err != nil && !errors.Is(err, io.EOF) {
			return 0, 0, err
		}
		for p := 0; p < na; p += pageSize {
			if !bytes.Equal(ba[p:min(p+pageSize, na)], bb[p:min(p+pageSize, na)]) {
				if first < 0 {
					first = off + int64(p)
				}
				n++
			}
		}
	}
	return n, first, nil
}
