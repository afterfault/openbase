// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !linux && !darwin && !windows

package term

// Open is not supported on this system.
func Open() (TTY, error) { return nil, ErrNotTerminal }
