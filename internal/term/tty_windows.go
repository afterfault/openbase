// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32                   = syscall.NewLazyDLL("kernel32.dll")
	procSetConsoleMode         = kernel32.NewProc("SetConsoleMode")
	procGetConsoleScreenBuffer = kernel32.NewProc("GetConsoleScreenBufferInfo")
)

const (
	enableProcessedInput      = 0x0001
	enableLineInput           = 0x0002
	enableEchoInput           = 0x0004
	enableMouseInput          = 0x0010
	enableQuickEditMode       = 0x0040
	enableExtendedFlags       = 0x0080
	enableVirtualTerminalIn   = 0x0200
	enableProcessedOutput     = 0x0001
	enableVirtualTerminalOut  = 0x0004
	disableNewlineAutoReturn  = 0x0008
	resizePollInterval        = 250 * time.Millisecond
	windowsTerminalMinColumns = 1
)

type winTTY struct {
	in, out           *os.File
	inMode, outMode   uint32
	resized           chan struct{}
	stop              chan struct{}
	once              sync.Once
	lastCols, lastRow int
}

func setConsoleMode(h syscall.Handle, mode uint32) error {
	if r, _, err := procSetConsoleMode.Call(uintptr(h), uintptr(mode)); r == 0 {
		return err
	}
	return nil
}

// Open switches the console to virtual-terminal input and output.
func Open() (TTY, error) {
	t := &winTTY{in: os.Stdin, out: os.Stdout, resized: make(chan struct{}, 1), stop: make(chan struct{})}
	inH, outH := syscall.Handle(t.in.Fd()), syscall.Handle(t.out.Fd())
	if syscall.GetConsoleMode(inH, &t.inMode) != nil || syscall.GetConsoleMode(outH, &t.outMode) != nil {
		return nil, ErrNotTerminal
	}
	in := t.inMode&^(enableProcessedInput|enableLineInput|enableEchoInput|enableMouseInput|enableQuickEditMode) | enableExtendedFlags | enableVirtualTerminalIn
	if err := setConsoleMode(inH, in); err != nil {
		return nil, err
	}
	if err := setConsoleMode(outH, t.outMode|enableProcessedOutput|enableVirtualTerminalOut|disableNewlineAutoReturn); err != nil {
		_ = setConsoleMode(inH, t.inMode)
		return nil, err
	}
	t.lastCols, t.lastRow, _, _, _ = t.Size()
	go t.poll()
	return t, nil
}

// poll reports size changes; the console has no resize signal.
func (t *winTTY) poll() {
	tick := time.NewTicker(resizePollInterval)
	defer tick.Stop()
	for {
		select {
		case <-t.stop:
			return
		case <-tick.C:
			c, r, _, _, err := t.Size()
			if err != nil || (c == t.lastCols && r == t.lastRow) {
				continue
			}
			t.lastCols, t.lastRow = c, r
			select {
			case t.resized <- struct{}{}:
			default:
			}
		}
	}
}

func (t *winTTY) Read(p []byte) (int, error)  { return readConsole(t.in, p) }
func (t *winTTY) Write(p []byte) (int, error) { return t.out.Write(p) }
func (t *winTTY) Resized() <-chan struct{}    { return t.resized }

func (t *winTTY) Size() (cols, rows, width, height int, err error) {
	var info struct {
		Size, Cursor        struct{ X, Y int16 }
		Attr                uint16
		Left, Top, Right, B int16
		MaxSize             struct{ X, Y int16 }
	}
	if r, _, e := procGetConsoleScreenBuffer.Call(t.out.Fd(), uintptr(unsafe.Pointer(&info))); r == 0 { //nolint:gosec // G103: console API
		return 0, 0, 0, 0, e
	}
	cols, rows = int(info.Right-info.Left)+1, int(info.B-info.Top)+1
	return max(cols, windowsTerminalMinColumns), rows, 0, 0, nil
}

func (t *winTTY) Restore() error {
	t.once.Do(func() { close(t.stop) })
	err := setConsoleMode(syscall.Handle(t.in.Fd()), t.inMode)
	if e := setConsoleMode(syscall.Handle(t.out.Fd()), t.outMode); err == nil {
		err = e
	}
	return err
}
