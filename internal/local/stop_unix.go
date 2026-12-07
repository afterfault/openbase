// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build unix

package local

import "syscall"

// canSignalStop: a daemon from before the hello exchange can be asked to
// stop with SIGTERM, on which it closes its browsers and exits.
const canSignalStop = true

func signalStop(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }
