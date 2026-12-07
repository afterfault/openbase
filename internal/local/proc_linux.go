// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package local

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// processes lists this user's processes.
func processes() ([]process, error) {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	uid := os.Getuid()
	var out []process
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != uid {
			continue
		}
		if p, err := processInfo(pid); err == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

// processInfo reads a process's parent and name: the program it ran, as
// its command line names it, since a runtime may rename its main thread
// (node calls it MainThread).
func processInfo(pid int) (process, error) {
	ppid, name, _, err := procStat(pid)
	if b, rerr := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline"); rerr == nil {
		if arg0, _, _ := strings.Cut(string(b), "\x00"); arg0 != "" {
			name = filepath.Base(arg0)
		}
	}
	return process{pid: pid, ppid: ppid, name: name}, err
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

// pidAlive reports whether a process runs. A zombie does not: a daemon
// that exited stays one while the client that started it runs.
func pidAlive(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	_, _, state, err := procStat(pid)
	return err != nil || state != "Z" && state != "X"
}
