// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package safefile

import (
	"errors"
	"io/fs"

	"golang.org/x/sys/unix"
)

// RenameNew renames from to the path to, which must not exist. On Linux
// RENAME_NOREPLACE makes the check and the rename one step; it returns an
// error wrapping fs.ErrExist when to appeared meanwhile.
func RenameNew(from, to string) error {
	err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EEXIST) {
		return &fs.PathError{Op: "rename", Path: to, Err: fs.ErrExist}
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) {
		return renameChecked(from, to)
	}
	return err
}
