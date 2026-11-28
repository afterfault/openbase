// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// --out replaces the file through a rename, so it must refuse a path that is
// a symlink, a FIFO or a device rather than silently replace it.
func TestVerifyCommentOutRefusesNonRegular(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "target.md")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.md")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	args := []string{"comment", "--id", "x", "--exit-code", "3", "--sha", "0123456789abcdef0123456789abcdef01234567", "--out"}
	for _, p := range []string{link, dir} {
		err := verifyComment(append(args[1:], p), os.Stdout)
		var e *exitError
		if !errors.As(err, &e) || e.code != verifyUsageOK || !strings.Contains(e.Error(), "not a regular file") {
			t.Fatalf("%s: want a usage error naming a non-regular file, got %v", p, err)
		}
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the symlink was replaced: %v %v", fi, err)
	}
	ok := filepath.Join(dir, "new.md")
	if err := verifyComment(append(args[1:], ok), os.Stdout); err != nil {
		t.Fatalf("a new regular file: %v", err)
	}
}
