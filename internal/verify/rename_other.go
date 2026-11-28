// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !linux

package verify

func renameNew(from, to string) error { return renameChecked(from, to) }
