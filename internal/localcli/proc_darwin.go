// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build darwin

package localcli

import (
	"errors"

	"golang.org/x/sys/unix"
)

func newLookup() lookup {
	return func(pid int) (int, string, error) {
		k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
		if err != nil {
			return 0, "", err
		}
		return int(k.Eproc.Ppid), unix.ByteSliceToString(k.Proc.P_comm[:]), nil
	}
}

func alive(pid int) bool {
	err := unix.Kill(pid, 0)
	return err == nil || errors.Is(err, unix.EPERM)
}
