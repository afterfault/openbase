// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !linux

package safefile

// RenameNew renames from to the path to, which must not exist. Without a
// rename that refuses to replace, it checks first, which leaves a short
// window; it returns an error wrapping fs.ErrExist when to is there.
func RenameNew(from, to string) error { return renameChecked(from, to) }
