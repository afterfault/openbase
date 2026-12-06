// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import "golang.org/x/sys/unix"

// unread reports how many written bytes pacat has not read yet. pacat reads
// only as fast as the audio server plays, so what it has read is how far
// playback has got.
func (p *micPlayer) unread() (int, error) {
	raw, err := p.in.SyscallConn()
	if err != nil {
		return 0, err
	}
	var n int
	var ioctlErr error
	if err := raw.Control(func(fd uintptr) { n, ioctlErr = unix.IoctlGetInt(int(fd), unix.TIOCINQ) }); err != nil { // #nosec G115 -- a file descriptor
		return 0, err
	}
	return n, ioctlErr
}
