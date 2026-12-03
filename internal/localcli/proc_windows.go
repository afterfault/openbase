// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build windows

package localcli

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// newLookup reads the process table once, on first use.
func newLookup() lookup {
	type proc struct {
		parent int
		name   string
	}
	var (
		once  sync.Once
		table map[int]proc
		err   error
	)
	return func(pid int) (int, string, error) {
		once.Do(func() {
			table = map[int]proc{}
			var snap windows.Handle
			snap, err = windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
			if err != nil {
				return
			}
			defer func() { _ = windows.CloseHandle(snap) }()
			var e windows.ProcessEntry32
			e.Size = uint32(unsafe.Sizeof(e))
			for perr := windows.Process32First(snap, &e); perr == nil; perr = windows.Process32Next(snap, &e) {
				table[int(e.ProcessID)] = proc{int(e.ParentProcessID), windows.UTF16ToString(e.ExeFile[:])}
			}
		})
		if err != nil {
			return 0, "", err
		}
		p, ok := table[pid]
		if !ok {
			return 0, "", fmt.Errorf("process %d not found", pid)
		}
		return p.parent, p.name, nil
	}
}

// stillActive is the exit code of a process that has not exited.
const stillActive = 259

func alive(pid int) bool {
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
