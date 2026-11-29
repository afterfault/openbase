// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package exit

import "os"

// ownerOnly makes path (a folder when dir) readable and writable by its
// owner only: 0700 for the folder, 0600 for a file.
func ownerOnly(path string, dir bool) error {
	mode := os.FileMode(0o600)
	if dir {
		mode = 0o700
	}
	return os.Chmod(path, mode)
}
