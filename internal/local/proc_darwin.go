// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build darwin

package local

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// sZomb is a zombie's p_stat.
const sZomb = 5

// processes lists this user's processes.
func processes() ([]process, error) {
	ks, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return nil, err
	}
	out := make([]process, 0, len(ks))
	for i := range ks {
		out = append(out, process{pid: int(ks[i].Proc.P_pid), ppid: int(ks[i].Eproc.Ppid), name: unix.ByteSliceToString(ks[i].Proc.P_comm[:])})
	}
	return out, nil
}

// processInfo reads a process's parent and name.
func processInfo(pid int) (process, error) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return process{}, err
	}
	return process{pid: pid, ppid: int(k.Eproc.Ppid), name: unix.ByteSliceToString(k.Proc.P_comm[:])}, nil
}

// pidAlive reports whether a process runs; a zombie does not.
func pidAlive(pid int) bool {
	if err := unix.Kill(pid, 0); err != nil && !errors.Is(err, unix.EPERM) {
		return false
	}
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err != nil || k.Proc.P_pid != int32(pid) || k.Proc.P_stat != sZomb
}
