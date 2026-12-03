// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build windows

package local

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// debugPipe gives the browser its debugging pipe. Windows has no fd 3 and 4
// to pass, so the two pipe handles are inherited and named on the command
// line (--remote-debugging-io-pipes, Chrome and Edge 117 and later).
func debugPipe(cmd *exec.Cmd, in, out *os.File) []string {
	h := []syscall.Handle{syscall.Handle(in.Fd()), syscall.Handle(out.Fd())}
	for _, x := range h {
		// Only inheritable handles can be passed on.
		_ = windows.SetHandleInformation(windows.Handle(x), windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT)
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.AdditionalInheritedHandles = append(cmd.SysProcAttr.AdditionalInheritedHandles, h...)
	return []string{"--remote-debugging-pipe", fmt.Sprintf("--remote-debugging-io-pipes=%d,%d", uint64(h[0]), uint64(h[1]))}
}
