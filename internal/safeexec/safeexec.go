// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package safeexec starts programs whose origin was decided on purpose.
// Reviews kept finding commands taken from files an attacker can write: a
// project's MCP config cloned with a repository, a check file, a PATH entry
// (bug class 1). A Program can only be made these ways, and each says
// where the program came from:
//
//   - Fixed: a name on this package's short list of system tools OpenBase
//     runs (git, xdg-open and so on), found only in fixed system folders
//     (/usr/bin, /usr/local/bin, /opt/homebrew/bin, System32, ...). PATH
//     is not read, so no PATH entry can put another program first.
//   - DevTool: a developer tool (go, bun, docker) found on PATH, never in
//     the current directory (exec.ErrDot). The developer's own PATH picks
//     it, so scripts/guardrails allows it only in scripts/ and test helper
//     packages, never in shipped code.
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
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

// fixed are the system tools OpenBase itself runs by name.
var fixed = map[string]bool{
	"certutil": true, "git": true, "launchctl": true, "open": true, "rundll32": true,
	"schtasks": true, "secret-tool": true, "security": true, "systemctl": true, "xdg-open": true,
	// Local mode names the shared libraries a downloaded browser lacks.
	"ldd": true,
	// The session firewall loads its rules with these.
	"iptables-nft-restore": true, "iptables-restore": true, "ip6tables-nft-restore": true, "ip6tables-restore": true, "nft": true,
	// The experimental Firecracker runtime makes its tap devices with this.
	"ip": true,
}

// devTools are the developer tools scripts and tests run by name.
var devTools = map[string]bool{"bun": true, "docker": true, "go": true}

// systemDirs are the only folders Fixed looks in, in this order. The system
// or its package manager owns them, so a PATH entry that a user, a project or
// an installer added cannot put another program in front of them.
func systemDirs() []string {
	if runtime.GOOS == "windows" {
		var dirs []string
		if root := os.Getenv("SystemRoot"); filepath.IsAbs(root) {
			dirs = append(dirs, filepath.Join(root, "System32"))
		}
		if pf := os.Getenv("ProgramFiles"); filepath.IsAbs(pf) {
			dirs = append(dirs, filepath.Join(pf, "Git", "cmd"))
		}
		return dirs
	}
	return []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin", "/usr/local/bin", "/opt/homebrew/bin"}
}

// Fixed finds a tool from the fixed list in the system folders. PATH is not
// read.
func Fixed(name string) (Program, error) {
	if !fixed[name] {
		return Program{}, fmt.Errorf("safeexec: %q is not on the fixed list of tools; use Abs or OptIn", name)
	}
	for _, dir := range systemDirs() {
		// A path with a separator is checked as it is (with PATHEXT on
		// Windows); PATH is not searched.
		if p, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return Program{path: p}, nil
		}
	}
	return Program{}, fmt.Errorf("safeexec: %s is not installed in %s: %w", name, strings.Join(systemDirs(), ", "), exec.ErrNotFound)
}

// DevTool finds a developer tool (go, bun, docker) on PATH, never in the
// current directory. Only repository scripts and test helpers use it
// (scripts/guardrails, rule devtool): there, the developer's own PATH is
// the right place to look.
func DevTool(name string) (Program, error) {
	if !devTools[name] {
		return Program{}, fmt.Errorf("safeexec: %q is not a developer tool; use Fixed, Abs or OptIn", name)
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
