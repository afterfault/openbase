// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import "syscall"

// disableCoreDumps sets the agent's core file size limit, soft and hard, to
// zero; every process it starts afterwards (Chromium, its renderers, the
// display and audio servers) inherits it and cannot raise it again.
//
// A core dump is written by the session host's kernel, outside the sandbox:
// with kernel.core_pattern piping to a handler such as systemd-coredump (the
// default wherever it is installed, as on Ubuntu and Fedora), the kernel
// streams a crashed renderer's whole memory to that handler, and the process
// is not dead, so Chromium does not report the crash, until the handler has
// read it. Measured on a GitHub-hosted Ubuntu runner, one renderer crash took more
// than three minutes to be reported, and the dump, which holds the page's
// memory, was kept on the host's disk. With the limit at zero the handler
// skips the dump at once and the crash is reported within milliseconds.
// Chromium's own crash reports (crashpad minidumps inside the sandbox) do not
// use core dumps and are unaffected.
func disableCoreDumps() error {
	return syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{Cur: 0, Max: 0})
}
