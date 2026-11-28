// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package safefile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func needSymlinks(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
}

func mode(t *testing.T, p string) fs.FileMode {
	t.Helper()
	st, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestWriteSecretIs0600EvenOverAWiderFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix modes on Windows")
	}
	p := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(p, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteSecret(p, []byte("ob_live_new")); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, p); m != 0o600 {
		t.Fatalf("mode %o, want 600", m)
	}
	if b, _ := os.ReadFile(p); string(b) != "ob_live_new" {
		t.Fatalf("content %q", b)
	}
}

func TestWriteAtomicReplacesASymlinkInsteadOfFollowingIt(t *testing.T) {
	needSymlinks(t)
	dir := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "config.json")
	if err := os.Symlink(victim, p); err != nil {
		t.Fatal(err)
	}
	if err := WriteSecret(p, []byte("secret")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("wrote through the symlink: victim now %q", b)
	}
	if st, _ := os.Lstat(p); st.Mode()&fs.ModeSymlink != 0 {
		t.Fatal("the path is still a symlink")
	}
}

func TestWriteAtomicLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	for range 3 {
		if err := WriteAtomic(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("left %d entries", len(entries))
	}
	// A folder that does not exist fails without creating anything.
	if err := WriteAtomic(filepath.Join(dir, "missing", "f"), nil, 0o600); err == nil {
		t.Fatal("wrote into a missing folder")
	}
}

func TestCreateRefusesExistingFilesAndSymlinks(t *testing.T) {
	needSymlinks(t)
	dir := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if err := Create(link, []byte("x"), SecretMode); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("Create through a dangling symlink: %v", err)
	}
	if _, err := os.Lstat(victim); !os.IsNotExist(err) {
		t.Fatal("the symlink's target was created")
	}
	p := filepath.Join(dir, "f")
	if err := Create(p, []byte("a"), SecretMode); err != nil {
		t.Fatal(err)
	}
	if err := Create(p, []byte("b"), SecretMode); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second Create: %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "a" {
		t.Fatalf("overwritten: %q", b)
	}
}

// A symlink planted at the backup name between choosing it and creating it
// (the check-then-write race in review 26 S4) is skipped, not followed.
func TestBackupSkipsAPlantedSymlink(t *testing.T) {
	needSymlinks(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "mcp.json")
	victim := filepath.Join(t.TempDir(), "victim")
	planted := false
	beforeCreate = func(name string) {
		if !planted {
			planted = true
			_ = os.Symlink(victim, name)
		}
	}
	defer func() { beforeCreate = nil }()
	now := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	b, err := Backup(p, ".openbase-backup-", []byte("ob_live_key"), SecretMode, now)
	if err != nil || !strings.HasSuffix(b, "20261128T090000Z-2") {
		t.Fatalf("backup %q %v", b, err)
	}
	if _, err := os.Lstat(victim); !os.IsNotExist(err) {
		t.Fatal("wrote through the planted symlink")
	}
	if runtime.GOOS != "windows" && mode(t, b) != 0o600 {
		t.Fatalf("backup mode %o", mode(t, b))
	}
	b2, err := Backup(p, ".openbase-backup-", []byte("again"), SecretMode, now)
	if err != nil || b2 == b || !strings.HasSuffix(b2, "-3") {
		t.Fatalf("second backup %q %v", b2, err)
	}
}

func TestInsideRefusesSymlinksOutOfTheRoot(t *testing.T) {
	needSymlinks(t)
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, l := range [][2]string{
		{filepath.Join(root, "file-link"), filepath.Join(outside, "config.json")},
		{filepath.Join(root, "dir-link"), outside},
		{filepath.Join(root, "sub", "up"), ".."},
		{filepath.Join(root, "inner"), filepath.Join(root, "sub")},
	} {
		if err := os.Symlink(l[1], l[0]); err != nil {
			t.Fatal(err)
		}
	}
	bad := []string{
		filepath.Join(root, "file-link"),
		filepath.Join(root, "dir-link", "mcp.json"),
		filepath.Join(root, "dir-link", "new", "deeper.json"),
		filepath.Join(root, ".."),
		outside,
	}
	for _, p := range bad {
		if err := Inside(root, p); !errors.Is(err, ErrOutside) {
			t.Errorf("Inside(%s) = %v, want ErrOutside", p, err)
		}
	}
	good := []string{
		filepath.Join(root, "new.json"),
		filepath.Join(root, "sub", "a", "b.json"),
		filepath.Join(root, "inner", "x.json"),
		filepath.Join(root, "sub", "up", "x"),
	}
	for _, p := range good {
		if err := Inside(root, p); err != nil {
			t.Errorf("Inside(%s) = %v", p, err)
		}
	}
}

func TestRootCreateStaysInside(t *testing.T) {
	needSymlinks(t)
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	r, err := OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	for _, name := range []string{"../escape", "out/x", "/etc/x"} {
		if err := r.Create(name, []byte("x"), SecretMode); err == nil {
			t.Errorf("Create(%q) wrote outside the root", name)
		}
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("files outside the root: %v", entries)
	}
	if err := r.Create("a/b/c.json", []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.Create("a/b/c.json", []byte("{}"), 0o644); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second Create: %v", err)
	}
}

func TestRenameNewRefusesAnExistingTarget(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "from"), filepath.Join(dir, "to")
	if err := os.Mkdir(from, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(to, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := RenameNew(from, to); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("RenameNew over an existing folder: %v", err)
	}
	if err := os.Remove(to); err != nil {
		t.Fatal(err)
	}
	if err := RenameNew(from, to); err != nil {
		t.Fatal(err)
	}
}
