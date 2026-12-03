// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package localcli is openbase b: browse commands an agent runs from its
// shell against a browser on its own machine. The commands run inside the
// local browser daemon, each caller in a session with its own browser
// context.
package localcli

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Caller is who runs a command: the session it works in, a process whose
// exit ends that session (0: none) and how the session was chosen.
type Caller struct {
	Session string
	Anchor  int
	Why     string
}

var sessionName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Identify names the caller's session, first of:
//
//  1. --session NAME (flag);
//  2. OPENBASE_SESSION;
//  3. CLAUDE_CODE_SESSION_ID, which Claude Code sets for each session; the
//     session ends with the process CLAUDE_PID names, when set;
//  4. the nearest ancestor process that is not a shell: an agent runs each
//     command in a new shell, so the shell changes every time but the agent
//     process does not. The session ends when that process exits.
func Identify(flag string, getenv func(string) string) (Caller, error) {
	if flag != "" {
		return named(flag, "--session")
	}
	if v := getenv("OPENBASE_SESSION"); v != "" {
		return named(v, "OPENBASE_SESSION")
	}
	if v := clean(getenv("CLAUDE_CODE_SESSION_ID")); v != "" {
		c := Caller{Session: "claude-" + v, Why: "CLAUDE_CODE_SESSION_ID"}
		if pid, err := strconv.Atoi(getenv("CLAUDE_PID")); err == nil && pid > 1 {
			c.Anchor = pid
		}
		return c, nil
	}
	pid, name := anchorProcess(os.Getppid(), newLookup())
	why := fmt.Sprintf("process %d, the nearest caller that is not a shell", pid)
	if name != "" {
		why = fmt.Sprintf("process %d (%s), the nearest caller that is not a shell", pid, name)
	}
	return Caller{Session: "pid-" + strconv.Itoa(pid), Anchor: pid, Why: why}, nil
}

func named(name, from string) (Caller, error) {
	if !sessionName.MatchString(name) {
		return Caller{}, fmt.Errorf("%s %q: use 1-64 letters, digits, '.', '_' and '-', starting with a letter or digit", from, name)
	}
	return Caller{Session: name, Why: from}, nil
}

// clean keeps the letters, digits and dashes of an ID, at most 48.
func clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			b.WriteRune(r)
		}
		if b.Len() == 48 {
			break
		}
	}
	return strings.TrimLeft(b.String(), "-")
}

// shells are the programs that sit between an agent and the command it runs:
// shells and the wrappers commands are run through.
var shells = map[string]bool{
	"sh": true, "bash": true, "dash": true, "zsh": true, "fish": true, "ksh": true, "mksh": true, "ash": true,
	"tcsh": true, "csh": true, "busybox": true, "nu": true, "elvish": true, "xonsh": true,
	"pwsh": true, "powershell": true, "cmd": true,
	"env": true, "sudo": true, "doas": true, "timeout": true, "nohup": true, "nice": true, "time": true,
	"xargs": true, "script": true, "stdbuf": true, "winpty": true, "openbase": true,
}

// isShell reports whether a process name is a shell or wrapper.
func isShell(name string) bool {
	n := strings.ToLower(strings.TrimPrefix(name, "-"))
	n = strings.TrimSuffix(n, ".exe")
	return shells[n]
}

// lookup returns a process's parent and name.
type lookup func(pid int) (parent int, name string, err error)

// anchorProcess walks up from pid past shells and wrappers and returns the
// first other process, and its name.
func anchorProcess(pid int, look lookup) (int, string) {
	name := ""
	for range 12 {
		parent, n, err := look(pid)
		if err != nil {
			return pid, name
		}
		name = n
		if !isShell(n) || parent <= 1 {
			return pid, n
		}
		pid = parent
	}
	return pid, name
}
