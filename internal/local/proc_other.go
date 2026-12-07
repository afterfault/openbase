// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build unix && !linux && !darwin

package local

import (
	"errors"
	"syscall"
)

var errNoProcessTable = errors.New("reading the process table is not supported here")

func processes() ([]process, error) { return nil, errNoProcessTable }

func processInfo(int) (process, error) { return process{}, errNoProcessTable }

// pidAlive reports whether a process runs (a zombie counts here).
func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
