// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package localcli

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func newLookup() lookup { return stat }

// stat reads a process's parent, name and state from /proc.
func stat(pid int) (int, string, error) {
	parent, name, _, err := procStat(pid)
	return parent, name, err
}

func procStat(pid int) (parent int, name, state string, err error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, "", "", err
	}
	s := string(b)
	i, j := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if i < 0 || j < i {
		return 0, "", "", errors.New("unreadable /proc stat")
	}
	f := strings.Fields(s[j+1:])
	if len(f) < 2 {
		return 0, "", "", errors.New("unreadable /proc stat")
	}
	parent, err = strconv.Atoi(f[1])
	return parent, s[i+1 : j], f[0], err
}

// alive reports whether a process runs (a zombie does not).
func alive(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	_, _, state, err := procStat(pid)
	return err != nil || state != "Z"
}
