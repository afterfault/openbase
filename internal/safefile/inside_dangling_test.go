// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package safefile

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Review of PR #36: a dangling link reached through a symlinked folder was
// judged from the folder's name, not where it points, so Inside passed a
// path that the kernel resolves (and O_CREATE creates) outside the root.
func TestInsideDanglingLinkUnderSymlinkedDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	base := t.TempDir()
	root := filepath.Join(base, "root")
	must(t, os.MkdirAll(filepath.Join(root, "a", "b"), 0o750))
	must(t, os.Symlink(".", filepath.Join(root, "sub")))
	must(t, os.Symlink("../victim", filepath.Join(root, "dang")))
	must(t, os.Symlink(filepath.Join(base, "victim-abs"), filepath.Join(root, "dang-abs")))
	must(t, os.Symlink(filepath.Join("a", "b"), filepath.Join(root, "deep")))
	must(t, os.Symlink("../../../victim-deep", filepath.Join(root, "a", "b", "x")))
	must(t, os.Symlink("inner", filepath.Join(root, "ok")))

	for _, p := range []string{
		filepath.Join(root, "sub", "dang"),
		filepath.Join(root, "sub", "sub", "dang"),
		filepath.Join(root, "sub", "dang-abs"),
		filepath.Join(root, "deep", "x"),
	} {
		if err := Inside(root, p); !errors.Is(err, ErrOutside) {
			t.Errorf("Inside(%s) = %v, want ErrOutside", p, err)
		}
	}
	// The verdict matches what the kernel does: creating through the path
	// lands outside the root.
	f, err := os.OpenFile(filepath.Join(root, "sub", "dang"), os.O_WRONLY|os.O_CREATE, 0o600) //nolint:gosec // test: show where the kernel creates it (O_EXCL would refuse the link)
	must(t, err)
	must(t, f.Close())
	if _, err := os.Stat(filepath.Join(base, "victim")); err != nil {
		t.Fatalf("expected the kernel to create %s: %v", filepath.Join(base, "victim"), err)
	}
	// A dangling link that stays inside, through the same folder, is fine.
	if err := Inside(root, filepath.Join(root, "sub", "ok")); err != nil {
		t.Errorf("Inside(sub/ok) = %v, want nil", err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
