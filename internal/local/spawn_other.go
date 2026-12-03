// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package local

import (
	"os/exec"
	"syscall"
)

// detached runs cmd in a session of its own, so it outlives the parent and
// its terminal.
func detached(cmd *exec.Cmd, _ bool) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
