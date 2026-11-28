// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package verify

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// renameNew renames a folder to a path that must not exist, atomically:
// RENAME_NOREPLACE fails instead of replacing anything created meanwhile.
func renameNew(from, to string) error {
	err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("%s appeared while the check ran; the proof is not written", to)
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) {
		return renameChecked(from, to)
	}
	return err
}
