// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package local

import (
	"os"
	"os/exec"
)

// debugPipe gives the browser its debugging pipe: it reads commands from
// fd 3 (in) and writes replies and events to fd 4 (out).
func debugPipe(cmd *exec.Cmd, in, out *os.File) []string {
	cmd.ExtraFiles = []*os.File{in, out}
	return []string{"--remote-debugging-pipe"}
}
