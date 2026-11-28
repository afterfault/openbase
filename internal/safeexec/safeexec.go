// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package safeexec starts programs whose origin was decided on purpose.
// Reviews kept finding commands taken from files an attacker can write: a
// project's MCP config cloned with a repository, a check file, a PATH entry
// (bug class 1). A Program can only be made three ways, and each says where
// the program came from:
//
//   - Fixed: a name on this package's short list of tools OpenBase runs
//     (git, docker and so on), found on PATH. A name with a path separator
//     is refused, and so is a match in the current directory (exec.ErrDot).
//   - Abs: an absolute path this code chose, such as an image-owned binary.
//   - OptIn: a command the user or operator chose explicitly (a flag, their
//     own user-scope config, an --allow-scripts check), with the reason.
//
// The lint rules ban exec.Command and exec.CommandContext outside this
// package; see docs/guardrails.md.
package safeexec

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// Program is an executable chosen on purpose. The zero Program runs nothing:
// its commands fail with ErrZero.
type Program struct {
	path string
	// why records an opt-in, for errors and logs.
	why string
}

// ErrZero is the error of a command made from the zero Program.
var ErrZero = errors.New("safeexec: no program was chosen")

// fixed are the tools OpenBase itself runs by name.
var fixed = map[string]bool{
	"bun": true, "certutil": true, "docker": true, "git": true, "go": true,
	"open": true, "rundll32": true, "secret-tool": true, "security": true, "xdg-open": true,
}

// Fixed finds a tool from the fixed list on PATH.
func Fixed(name string) (Program, error) {
	if !fixed[name] {
		return Program{}, fmt.Errorf("safeexec: %q is not on the fixed list of tools; use Abs or OptIn", name)
	}
	p, err := exec.LookPath(name)
	if err != nil {
		return Program{}, err
	}
	return Program{path: p}, nil
}

// Abs is a program at an absolute path this code chose.
func Abs(path string) (Program, error) {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return Program{}, fmt.Errorf("safeexec: %q is not an absolute path", path)
	}
	return Program{path: filepath.Clean(path)}, nil
}

// OptIn is a command the user or operator chose explicitly; why says how
// (for example "the --command flag" or "OPENBASE_FFMPEG"). A bare name is
// looked up on PATH, never in the current directory; a path is used as it is.
func OptIn(command, why string) (Program, error) {
	if command == "" || strings.ContainsRune(command, 0) || why == "" {
		return Program{}, errors.New("safeexec: an opt-in needs a command and a reason")
	}
	if !strings.ContainsAny(command, "/\\") {
		p, err := exec.LookPath(command)
		if err != nil {
			return Program{}, fmt.Errorf("%s (%s): %w", command, why, err)
		}
		command = p
	}
	return Program{path: command, why: why}, nil
}

// Path is the program's path ("" for the zero Program).
func (p Program) Path() string { return p.path }

// IsZero reports whether no program was chosen.
func (p Program) IsZero() bool { return p.path == "" }

// String names the program and, for an opt-in, why it may run.
func (p Program) String() string {
	if p.why != "" {
		return p.path + " (" + p.why + ")"
	}
	return p.path
}

// Command is exec.CommandContext for the program. Arguments are passed as
// they are, never through a shell.
func (p Program) Command(ctx context.Context, args ...string) *exec.Cmd {
	if p.path == "" {
		return &exec.Cmd{Err: ErrZero}
	}
	return exec.CommandContext(ctx, p.path, args...) //nolint:gosec // the one place commands are made; the Program says where it came from
}
