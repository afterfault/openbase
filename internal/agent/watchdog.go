// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// The watchdog runs in the sandbox every 5 seconds. It kills orphaned
// processes: any process whose parent died and that init (tini) adopted,
// other than the agent itself and the running browser's crash handler,
// together with everything below it. Those are
// renderer, GPU and utility processes a crashed or killed Chromium left
// behind, which nothing else would stop. Every 30 seconds it also asks the
// control plane whether its session is still live, and the agent exits
// (stopping the sandbox) when the session has ended or the control plane
// has not answered heartbeatMisses times in a row.
const (
	watchdogEvery   = 5 * time.Second
	heartbeatEvery  = 30 * time.Second
	heartbeatMisses = 20 // 10 minutes
)

// errSessionGone: the control plane says this sandbox's session is over.
var errSessionGone = errors.New("session is no longer live")

// proc is one line of /proc/<pid>/stat that the reaper needs.
type proc struct {
	pid, ppid int
	start     uint64 // starttime in clock ticks since boot: tells a reused pid apart
}

// readProc parses /proc/<pid>/stat. The command name (field 2) is in
// parentheses and may itself contain spaces and parentheses, so the fields
// after it are found from the last ')'.
func readProc(dir string, pid int) (proc, bool) {
	b, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(pid), "stat")) // #nosec G304 -- a numeric /proc entry
	if err != nil {
		return proc{}, false
	}
	return parseStat(b)
}

func parseStat(b []byte) (proc, bool) {
	open, end := bytes.IndexByte(b, '('), bytes.LastIndexByte(b, ')')
	if open < 1 || end < open {
		return proc{}, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b[:open])))
	if err != nil || pid <= 0 {
		return proc{}, false
	}
	// After the name: state, ppid, pgrp, session, tty_nr, tpgid, flags,
	// minflt, cminflt, majflt, cmajflt, utime, stime, cutime, cstime,
	// priority, nice, num_threads, itrealvalue, starttime.
	f := strings.Fields(string(b[end+1:]))
	if len(f) < 20 {
		return proc{}, false
	}
	ppid, err := strconv.Atoi(f[1])
	if err != nil || ppid < 0 {
		return proc{}, false
	}
	start, err := strconv.ParseUint(f[19], 10, 64)
	if err != nil {
		return proc{}, false
	}
	return proc{pid: pid, ppid: ppid, start: start}, true
}

// processes lists every process in dir (a /proc).
func processes(dir string) map[int]proc {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make(map[int]proc, len(entries))
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		if p, ok := readProc(dir, pid); ok && p.pid == pid {
			out[pid] = p
		}
	}
	return out
}

// orphans returns the processes to kill: each child of PID 1 other than
// self and those keep accepts, and all of their descendants.
func orphans(all map[int]proc, self int, keep func(proc) bool) []proc {
	children := map[int][]proc{}
	for _, p := range all {
		children[p.ppid] = append(children[p.ppid], p)
	}
	var out []proc
	var walk func(p proc)
	seen := map[int]bool{}
	walk = func(p proc) {
		if seen[p.pid] {
			return
		}
		seen[p.pid] = true
		out = append(out, p)
		for _, c := range children[p.pid] {
			walk(c)
		}
	}
	for _, p := range children[1] {
		if p.pid != self && p.pid != 1 && (keep == nil || !keep(p)) {
			walk(p)
		}
	}
	return out
}

// reaperEnabled: the reaper only runs where the agent is the one child of
// the sandbox's own init (the image's tini), so it can never reach processes
// of anything else, such as other containers of a pod sharing a process
// namespace.
func reaperEnabled(dir string) bool {
	if os.Getpid() == 1 || os.Getppid() != 1 {
		return false
	}
	comm, err := os.ReadFile(filepath.Join(dir, "1", "comm")) // #nosec G304 G703 -- init's /proc entry, a fixed path under dir
	return err == nil && strings.TrimSpace(string(comm)) == "tini"
}

// reap kills the orphans found in dir. Each pid is checked again just before
// the signal (same parent, same start time), so a pid reused by a new
// process in between is left alone.
func reap(dir string, self int, keep func(proc) bool, kill func(pid int) error) int {
	n := 0
	for _, p := range orphans(processes(dir), self, keep) {
		now, ok := readProc(dir, p.pid)
		if !ok || now.ppid != p.ppid || now.start != p.start {
			continue
		}
		if kill(p.pid) == nil {
			n++
		}
	}
	return n
}

// crashpadKeeper accepts the running browser's crash handler. Chromium
// starts chrome_crashpad_handler with a double fork and setsid, so init
// adopts it by design; it is not a leftover while its browser runs. It is
// recognised by its executable next to the browser's. Where the kernel
// does not let the agent read a process's exe link, the first argument of
// its command line is compared instead: that is the process's own claim,
// and the worst a false one does is escape the reaper, since every process
// in the sandbox is the image's.
func crashpadKeeper(dir string, browser func() int) func(proc) bool {
	exe := func(pid int) string {
		base := filepath.Join(dir, strconv.Itoa(pid))
		if p, err := os.Readlink(filepath.Join(base, "exe")); err == nil {
			return p
		}
		b, err := os.ReadFile(filepath.Join(base, "cmdline")) // #nosec G304 -- a numeric /proc entry
		if err != nil {
			return ""
		}
		arg, _, _ := bytes.Cut(b, []byte{0})
		return string(arg)
	}
	return func(p proc) bool {
		pid := browser()
		if pid <= 0 {
			return false
		}
		b := exe(pid)
		if !filepath.IsAbs(b) {
			return false
		}
		return exe(p.pid) == filepath.Join(filepath.Dir(b), "chrome_crashpad_handler")
	}
}

// browserPid is the running Chromium's pid, or 0.
func (st *state) browserPid() int {
	c := st.chrome.Load()
	if c == nil || c.cmd.Process == nil {
		return 0
	}
	select {
	case <-c.done:
		return 0
	default:
		return c.cmd.Process.Pid
	}
}

func (st *state) watchdog(ctx context.Context, exit context.CancelFunc, logger *slog.Logger) {
	const dir = "/proc"
	reaping := reaperEnabled(dir)
	keep := crashpadKeeper(dir, st.browserPid)
	self := os.Getpid()
	tick := time.NewTicker(watchdogEvery)
	defer tick.Stop()
	var lastBeat time.Time
	misses := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if reaping {
			if n := reap(dir, self, keep, func(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }); n > 0 {
				logger.Warn("watchdog killed orphaned processes", "count", n)
			}
		}
		if time.Since(lastBeat) < heartbeatEvery {
			continue
		}
		lastBeat = time.Now()
		switch err := st.heartbeat(ctx); {
		case err == nil:
			misses = 0
		case errors.Is(err, errSessionGone):
			logger.Warn("session ended on the control plane; stopping the sandbox")
			st.orphaned.Store(true)
			exit()
			return
		case ctx.Err() != nil:
			return
		default:
			// Counted per attempt, not by elapsed time: a sandbox frozen by
			// idle sleep makes no attempts and so misses none.
			if misses++; misses >= heartbeatMisses {
				logger.Warn("control plane unreachable for too long; stopping the sandbox")
				st.orphaned.Store(true)
				exit()
				return
			}
		}
	}
}

// heartbeat asks the control plane whether this sandbox's session is still
// live. A warm sandbox no session has claimed yet is the pool manager's to
// stop and asks nothing.
func (st *state) heartbeat(ctx context.Context) error {
	id := st.who()
	if st.cfg.Control == nil || id.ID == "" || strings.HasPrefix(id.ID, "warm-") {
		return nil
	}
	target, err := st.controlURL("/internal/v1/sessions/" + url.PathEscape(id.ID) + "/alive")
	if err != nil {
		return nil // no control plane configured: nothing to ask
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+id.Token)
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		return errors.New("heartbeat failed")
	}
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusGone:
		// Only 410: a 404 can be a control plane without this route.
		return errSessionGone
	default:
		return errors.New("heartbeat returned HTTP " + strconv.Itoa(resp.StatusCode))
	}
}
