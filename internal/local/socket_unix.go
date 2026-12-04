// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build unix

package local

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

const shortSocketHint = " (or, on Linux, XDG_RUNTIME_DIR to a short directory only you can open)"

// tmpRoot holds the per-user socket directories; /tmp itself, not $TMPDIR,
// which is long on macOS. Tests change it, and currentUID.
var (
	tmpRoot    = "/tmp"
	currentUID = os.Getuid
)

// shortSockets lists the short places for the socket named name: on Linux
// $XDG_RUNTIME_DIR/openbase-<name>.sock, then, everywhere,
// /tmp/openbase-<uid>/<name>.sock. It explains each place it cannot use.
func shortSockets(name string) (paths, problems []string) {
	if runtime.GOOS == "linux" {
		if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
			if err := privateDir(xdg); err != nil {
				problems = append(problems, "XDG_RUNTIME_DIR: "+err.Error())
			} else {
				paths = append(paths, filepath.Join(xdg, "openbase-"+name+".sock"))
			}
		}
	}
	dir := filepath.Join(tmpRoot, fmt.Sprintf("openbase-%d", currentUID()))
	if err := userTmpDir(dir); err != nil {
		problems = append(problems, err.Error())
	} else {
		paths = append(paths, filepath.Join(dir, name+".sock"))
	}
	return paths, problems
}

// userTmpDir makes dir, a directory only this user can open, or checks the
// one already there: one another user owns, or a symbolic link, could hand
// the socket to someone else, so it is refused.
func userTmpDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	fi, err := ownDir(dir)
	if err != nil {
		return err
	}
	if fi.Mode().Perm() != 0o700 {
		return os.Chmod(dir, 0o700) //nolint:gosec // a directory: its owner needs x to enter it
	}
	return nil
}

// privateDir checks that dir is a directory of this user's that no one else
// can open.
func privateDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("%s is not an absolute path", dir)
	}
	fi, err := ownDir(dir)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("refusing %s: other users can open it", dir)
	}
	return nil
}

// ownDir checks that dir is a directory, not a symbolic link, and that this
// user owns it.
func ownDir(dir string) (fs.FileInfo, error) {
	fi, err := os.Lstat(dir) //nolint:gosec // dir is XDG_RUNTIME_DIR or this user's /tmp directory: checking it is the point
	if err != nil {
		return nil, err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("refusing %s: it is a symbolic link", dir)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("refusing %s: it is not a directory", dir)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int64(st.Uid) != int64(currentUID()) {
		return nil, fmt.Errorf("refusing %s: another user owns it", dir)
	}
	return fi, nil
}
