//go:build !linux && !darwin && !windows

package term

// Open is not supported on this system.
func Open() (TTY, error) { return nil, ErrNotTerminal }
