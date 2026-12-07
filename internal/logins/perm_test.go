// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package logins

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/afterfault/openbase/internal/browser"
)

func one(name string) browser.State {
	return browser.State{Cookies: []browser.StateCookie{{Name: name, Value: "v", Domain: "example.com", Path: "/", Expires: -1}}}
}

func wantMode(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != want || fi.Mode()&fs.ModeSymlink != 0 {
		t.Fatalf("%s: mode %v, want %v", filepath.Base(path), fi.Mode(), want)
	}
}

// A saved login, its folder and its lock file are the owner's only, and
// stay so after each write-back, even when something loosened them.
func TestSavedLoginStaysOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	p := Path(dir, "work")
	if _, err := Update(dir, "work", browser.State{}, one("a")); err != nil {
		t.Fatal(err)
	}
	wantMode(t, filepath.Dir(p), 0o700)
	wantMode(t, p, 0o600)
	wantMode(t, p+".lock", 0o600)
	if err := os.Chmod(filepath.Dir(p), 0o755); err != nil { //nolint:gosec // loosened on purpose
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil { //nolint:gosec // loosened on purpose
		t.Fatal(err)
	}
	if _, err := Update(dir, "work", one("a"), one("b")); err != nil {
		t.Fatal(err)
	}
	wantMode(t, filepath.Dir(p), 0o700)
	wantMode(t, p, 0o600)
	// No temporary file is left beside it.
	list, _ := os.ReadDir(filepath.Dir(p))
	for _, e := range list {
		if e.Name() != "work.json" && e.Name() != "work.json.lock" {
			t.Fatalf("left in the logins folder: %s", e.Name())
		}
	}
}

// A symbolic link planted at the lock file or at the saved login never
// leads a write-back to a file outside: the file it points at keeps its
// contents and mode.
func TestSavedLoginIgnoresPlantedLinks(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	p := Path(dir, "work")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(outside, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil { //nolint:gosec // a file the test owns
		t.Fatal(err)
	}
	untouched := func() {
		t.Helper()
		b, err := os.ReadFile(victim) //nolint:gosec // the test's file
		if err != nil || string(b) != "keep" {
			t.Fatalf("the file a link pointed at changed: %q %v", b, err)
		}
		wantMode(t, victim, 0o644)
	}
	if err := os.Symlink(victim, p+".lock"); err != nil {
		t.Fatal(err)
	}
	if _, err := Update(dir, "work", browser.State{}, one("a")); err != nil {
		t.Fatal(err)
	}
	untouched()
	wantMode(t, p, 0o600)

	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, p); err != nil {
		t.Fatal(err)
	}
	// The link's target is no saved login, so the write-back may fail; it
	// must not write through the link.
	_, _ = Update(dir, "work", browser.State{}, one("b"))
	untouched()
}
