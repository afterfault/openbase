package term

import (
	"errors"
	"io"
)

// ErrNotTerminal reports that standard input or output is not a terminal.
var ErrNotTerminal = errors.New("openbase term needs an interactive terminal on standard input and output")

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
