// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// restoreOOMFloor keeps a page that runs out of memory from taking the
// session with it. The kernel's OOM killer kills the process with the most
// resident memory plus oom_score_adj thousandths of the sandbox's memory
// limit. The runtime starts every process in the sandbox at a low
// oom_score_adj (the Docker runtime at -999), and Chromium raises its
// renderers to 300 and its utility and GPU processes, which it restarts, to
// 200. But Chromium also sets its browser process and zygotes to 0 as each
// starts, and the zygote in its own PID namespace writes that 0 to PID 1 of
// the sandbox (tini). Left there, the browser process, whose resident memory
// is mostly the Chromium binary it maps, ranks right after the renderers at a
// small memory limit, and an out-of-memory page killed it when the killer
// took more than one victim within milliseconds.
//
// After Chromium has started, restoreOOMFloor puts every process in dir (a
// /proc) other than renderer, utility and GPU processes back at the agent's
// own oom_score_adj, the value the runtime started the sandbox at. A value
// the runtime wrote is also the lowest the sandbox may set without
// CAP_SYS_RESOURCE, so this needs no capability; when it is 0 or more there is
// no floor to restore and nothing changes. Chromium sets these values once,
// as each process starts, and the processes it starts later inherit the
// floor before they raise themselves.
func restoreOOMFloor(dir string) (lowered int, err error) {
	floor, err := readOOMScoreAdj(dir, "self")
	if err != nil || floor >= 0 {
		return 0, err
	}
	// /proc entries are not regular files and cannot be replaced atomically;
	// a root keeps each write inside dir.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	var errs []error
	for pid := range processes(dir) {
		name := strconv.Itoa(pid)
		cmd, err := os.ReadFile(filepath.Join(dir, name, "cmdline")) // #nosec G304 -- a numeric /proc entry
		if err != nil || len(cmd) == 0 || tabProcess(string(cmd)) {
			continue
		}
		adj, err := readOOMScoreAdj(dir, name)
		if err != nil || adj <= floor {
			continue
		}
		f, err := root.OpenFile(filepath.Join(name, "oom_score_adj"), os.O_WRONLY|os.O_TRUNC, 0)
		if err == nil {
			_, err = f.WriteString(strconv.Itoa(floor))
			err = errors.Join(err, f.Close())
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("pid %d: %w", pid, err))
			continue
		}
		lowered++
	}
	return lowered, errors.Join(errs...)
}

// tabProcess reports whether a /proc cmdline is one of the Chromium processes
// a page that runs out of memory may cost: a renderer, or a utility or GPU
// process, which Chromium restarts. Chromium may rewrite its command line
// into one space-separated string, so NULs and spaces both separate arguments.
func tabProcess(cmdline string) bool {
	args := " " + strings.ReplaceAll(cmdline, "\x00", " ") + " "
	for _, t := range []string{" --type=renderer ", " --type=utility ", " --type=gpu-process "} {
		if strings.Contains(args, t) {
			return true
		}
	}
	return false
}

func readOOMScoreAdj(dir, pid string) (int, error) {
	b, err := os.ReadFile(filepath.Join(dir, pid, "oom_score_adj")) // #nosec G304 -- a numeric /proc entry or self
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(b)))
}
