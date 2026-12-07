// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// processes lists the processes on the machine (Windows does not say whose
// they are without opening each).
func processes() ([]process, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = windows.CloseHandle(snap) }()
	var out []process
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for perr := windows.Process32First(snap, &e); perr == nil; perr = windows.Process32Next(snap, &e) {
		out = append(out, process{pid: int(e.ProcessID), ppid: int(e.ParentProcessID), name: windows.UTF16ToString(e.ExeFile[:])})
	}
	return out, nil
}

// processInfo reads a process's parent and name.
func processInfo(pid int) (process, error) {
	ps, err := processes()
	if err != nil {
		return process{}, err
	}
	for _, p := range ps {
		if p.pid == pid {
			return p, nil
		}
	}
	return process{}, fmt.Errorf("process %d not found", pid)
}

// stillActive is the exit code of a process that has not exited.
const stillActive = 259

// pidAlive reports whether a process runs.
func pidAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var code uint32
	if windows.GetExitCodeProcess(h, &code) != nil {
		return true
	}
	return code == stillActive
}
