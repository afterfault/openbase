// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
)

func statLine(pid, ppid int, comm string, start uint64) string {
	// pid (comm) state ppid pgrp session tty tpgid flags minflt cminflt majflt
	// cmajflt utime stime cutime cstime priority nice threads itreal starttime ...
	return strconv.Itoa(pid) + " (" + comm + ") S " + strconv.Itoa(ppid) + " 1 1 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 " + strconv.FormatUint(start, 10) + " 1000 10 0\n"
}

// A command name may hold spaces and parentheses ("chrome) S 1"): the fields
// must be read after the last ')', or a process could fake its parent.
func TestParseStatHostileNames(t *testing.T) {
	for _, tc := range []struct {
		comm string
		ppid int
	}{
		{"chrome", 7}, {"a b", 7}, {"x) S 1 1 1", 7}, {"((", 7}, {")", 7}, {"", 7},
	} {
		p, ok := parseStat([]byte(statLine(42, tc.ppid, tc.comm, 99)))
		if !ok || p.pid != 42 || p.ppid != tc.ppid || p.start != 99 {
			t.Errorf("comm %q: got %+v ok=%v", tc.comm, p, ok)
		}
	}
	for _, bad := range []string{"", "42", "42 (x", "x (y) S 1", "42 (y) S", "-3 (y) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 5"} {
		if _, ok := parseStat([]byte(bad)); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestOrphansAreInitChildrenAndTheirTrees(t *testing.T) {
	all := map[int]proc{}
	add := func(pid, ppid int) { all[pid] = proc{pid: pid, ppid: ppid, start: uint64(pid)} }
	add(1, 0)   // tini
	add(7, 1)   // the agent
	add(8, 7)   // Chromium, the agent's child
	add(9, 8)   // its renderer
	add(20, 1)  // an orphaned renderer
	add(21, 20) // ...and its child
	add(22, 21) // ...and grandchild
	add(30, 0)  // docker exec: parent outside the namespace, left alone
	got := []int{}
	add(23, 1)  // the browser's crash handler, kept
	add(24, 23) // ...with anything below it
	keep := func(p proc) bool { return p.pid == 23 }
	for _, p := range orphans(all, 7, keep) {
		got = append(got, p.pid)
	}
	slices.Sort(got)
	if !slices.Equal(got, []int{20, 21, 22}) {
		t.Fatalf("orphans %v, want [20 21 22]", got)
	}
}

func TestReapSkipsReusedPids(t *testing.T) {
	dir := t.TempDir()
	write := func(pid, ppid int, start uint64) {
		d := filepath.Join(dir, strconv.Itoa(pid))
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "stat"), []byte(statLine(pid, ppid, "chrome", start)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(1, 0, 1)
	write(7, 1, 2)
	write(20, 1, 3)
	write(21, 20, 4)
	var killed []int
	n := reap(dir, 7, nil, func(pid int) error {
		killed = append(killed, pid)
		if pid == 20 {
			// pid 21 exits and its number is reused by a new process of
			// the agent before the reaper reaches it.
			write(21, 7, 50)
		}
		return nil
	})
	if n != 1 || !slices.Equal(killed, []int{20}) {
		t.Fatalf("killed %v (n=%d), want only 20", killed, n)
	}
	if processes(dir)[7].ppid != 1 {
		t.Fatal("agent entry changed")
	}
	if reaperEnabled(dir) {
		t.Fatal("the reaper must not run when this process is not init's child running under tini")
	}
}

func TestHeartbeatAnswers(t *testing.T) {
	for _, tc := range []struct {
		status int
		gone   bool
		miss   bool
	}{
		{200, false, false}, {410, true, false}, {404, false, true}, {401, false, true}, {500, false, true},
	} {
		var auth, path string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auth, path = r.Header.Get("Authorization"), r.URL.EscapedPath()
			w.WriteHeader(tc.status)
		}))
		u, _ := url.Parse(srv.URL)
		st := newState(config.Agent{ID: "s/1", Token: "tok", Control: u}, t.TempDir())
		err := st.heartbeat(context.Background())
		srv.Close()
		if auth != "Bearer tok" || path != "/internal/v1/sessions/s%2F1/alive" {
			t.Fatalf("%d: sent %q to %q", tc.status, auth, path)
		}
		switch {
		case tc.gone && !errors.Is(err, errSessionGone):
			t.Errorf("%d: %v, want session gone", tc.status, err)
		case tc.miss && (err == nil || errors.Is(err, errSessionGone)):
			t.Errorf("%d: %v, want a missed heartbeat", tc.status, err)
		case !tc.gone && !tc.miss && err != nil:
			t.Errorf("%d: %v", tc.status, err)
		}
	}
	// A warm sandbox is the pool manager's and asks nothing.
	st := newState(config.Agent{ID: "warm-abc", Token: "tok", Control: &url.URL{Scheme: "http", Host: "127.0.0.1:1"}}, t.TempDir())
	if err := st.heartbeat(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// The watchdog stops the sandbox after heartbeatMisses unanswered attempts,
// and at once on 410, setting orphaned for the exit code.
func TestWatchdogStopsOnGone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusGone) }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	st := newState(config.Agent{ID: "s1", Token: "tok", Control: u}, t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { st.watchdog(ctx, cancel, st.log); close(done) }()
	select {
	case <-done:
	case <-time.After(watchdogEvery + 5*time.Second):
		t.Fatal("watchdog did not stop the sandbox")
	}
	if !st.orphaned.Load() || ctx.Err() == nil {
		t.Fatal("orphaned not set or context not cancelled")
	}
}

func TestCrashpadKeeper(t *testing.T) {
	dir := t.TempDir()
	link := func(pid int, target string) {
		d := filepath.Join(dir, strconv.Itoa(pid))
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if target != "" {
			if err := os.Symlink(target, filepath.Join(d, "exe")); err != nil {
				t.Fatal(err)
			}
		}
	}
	cmdline := func(pid int, argv0 string) {
		link(pid, "")
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(pid), "cmdline"), []byte(argv0+"\x00--monitor-self\x00"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link(17, "/usr/lib/chromium/chromium")
	link(23, "/usr/lib/chromium/chrome_crashpad_handler")
	link(24, "/usr/bin/sleep")
	link(25, "/tmp/x/chrome_crashpad_handler")
	cmdline(26, "/usr/lib/chromium/chrome_crashpad_handler")
	cmdline(27, "chrome_crashpad_handler")
	browser := 17
	keep := crashpadKeeper(dir, func() int { return browser })
	for pid, want := range map[int]bool{23: true, 24: false, 25: false, 26: true, 27: false, 99: false} {
		if got := keep(proc{pid: pid, ppid: 1}); got != want {
			t.Errorf("pid %d kept=%v, want %v", pid, got, want)
		}
	}
	// Once the browser is gone its crash handler is a leftover too.
	browser = 0
	if keep(proc{pid: 23, ppid: 1}) {
		t.Fatal("kept the crash handler of a browser that is not running")
	}
	// A browser whose executable cannot be read keeps nothing.
	cmdline(18, "chromium")
	browser = 18
	if keep(proc{pid: 23, ppid: 1}) {
		t.Fatal("relative browser path matched")
	}
}
