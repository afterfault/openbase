// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build unix

package agent

import (
	"errors"
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// idleAlive reports whether c is open with nothing to read, as a warm CDP
// connection must be: Chromium sends nothing on one before its first command,
// so an end of file, a reset or any data (a close frame) means it is over.
// It peeks at the socket without waiting, so it costs no round trip.
func idleAlive(c net.Conn) bool {
	sc, ok := c.(syscall.Conn)
	if !ok {
		return false
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return false
	}
	alive := false
	err = raw.Read(func(fd uintptr) bool {
		var b [1]byte
		_, _, perr := unix.Recvfrom(int(fd), b[:], unix.MSG_PEEK|unix.MSG_DONTWAIT) //nolint:gosec // a file descriptor fits an int
		alive = errors.Is(perr, unix.EAGAIN) || errors.Is(perr, unix.EINTR)
		return true
	})
	return err == nil && alive
}
