// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux || darwin

package term

import (
	"os"
	"os/signal"
	"syscall"
	"unsafe"
)

type unixTTY struct {
	in, out *os.File
	saved   syscall.Termios
	resized chan struct{}
	sigs    chan os.Signal
}

func ioctl(fd uintptr, req uint, arg unsafe.Pointer) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(req), uintptr(arg)); e != 0 {
		return e
	}
	return nil
}

// Open puts the process's terminal into raw mode.
func Open() (TTY, error) {
	t := &unixTTY{in: os.Stdin, out: os.Stdout, resized: make(chan struct{}, 1), sigs: make(chan os.Signal, 1)}
	if err := ioctl(t.in.Fd(), ioctlGetTermios, unsafe.Pointer(&t.saved)); err != nil { //nolint:gosec // G103: termios ioctl
		return nil, ErrNotTerminal
	}
	if _, _, _, _, err := t.Size(); err != nil {
		return nil, ErrNotTerminal
	}
	raw := t.saved
	raw.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	raw.Oflag &^= syscall.OPOST
	raw.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	raw.Cflag &^= syscall.CSIZE | syscall.PARENB
	raw.Cflag |= syscall.CS8
	raw.Cc[syscall.VMIN] = 1
	raw.Cc[syscall.VTIME] = 0
	if err := ioctl(t.in.Fd(), ioctlSetTermios, unsafe.Pointer(&raw)); err != nil { //nolint:gosec // G103: termios ioctl
		return nil, err
	}
	signal.Notify(t.sigs, syscall.SIGWINCH)
	go func() {
		for range t.sigs {
			select {
			case t.resized <- struct{}{}:
			default:
			}
		}
	}()
	return t, nil
}

func (t *unixTTY) Read(p []byte) (int, error)  { return t.in.Read(p) }
func (t *unixTTY) Write(p []byte) (int, error) { return t.out.Write(p) }
func (t *unixTTY) Resized() <-chan struct{}    { return t.resized }

func (t *unixTTY) Size() (cols, rows, width, height int, err error) {
	var ws struct{ Row, Col, X, Y uint16 }
	if err = ioctl(t.out.Fd(), syscall.TIOCGWINSZ, unsafe.Pointer(&ws)); err != nil { //nolint:gosec // G103: winsize ioctl
		return 0, 0, 0, 0, err
	}
	return int(ws.Col), int(ws.Row), int(ws.X), int(ws.Y), nil
}

func (t *unixTTY) Restore() error {
	signal.Stop(t.sigs)
	return ioctl(t.in.Fd(), ioctlSetTermios, unsafe.Pointer(&t.saved)) //nolint:gosec // G103: termios ioctl
}
