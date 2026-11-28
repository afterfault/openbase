// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"errors"
	"io"
)

// ErrNotTerminal reports that standard input or output is not a terminal.
var ErrNotTerminal = errors.New("openbase term needs an interactive terminal on standard input and output")

// readConsole reads from a Windows console. Go's console reader treats
// Ctrl+Z (0x1A) as end of file: it consumes the byte and reports io.EOF. With
// processed input off, that byte is a key press (undo in most pages), so it is
// handed back as the byte instead.
func readConsole(r io.Reader, p []byte) (int, error) {
	n, err := r.Read(p)
	if n == 0 && errors.Is(err, io.EOF) && len(p) > 0 {
		p[0] = 0x1a
		return 1, nil
	}
	return n, err
}

// TTY is the terminal the client draws on.
type TTY interface {
	io.ReadWriter
	// Size returns the size in cells and, when the system knows it, in pixels.
	Size() (cols, rows, width, height int, err error)
	// Resized delivers a value whenever the terminal may have changed size.
	Resized() <-chan struct{}
	// Restore returns the terminal to the mode it had before Open.
	Restore() error
}
