// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package local

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeBrowserExe makes the test binary the browser leases start (see
// fakeBrowser), with helpers that exit at once.
func fakeBrowserExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stop := t.TempDir()
	if err := os.WriteFile(filepath.Join(stop, "stop"), nil, 0o600); err != nil { //nolint:forbidigo // a marker file in the test's own directory
		t.Fatal(err)
	}
	t.Setenv(fakeBrowserEnv, "browser")
	t.Setenv("OPENBASE_TEST_FAKE_STOP", stop)
	return exe
}

// newerSpawn starts the newer daemon, after checking that the older one has
// gone with its browser: never two on one profile.
func newerSpawn(t *testing.T, old *testDaemon, browserPid *atomic.Int64, spawned *atomic.Int32) func(string) error {
	return func(dir string) error {
		if !old.exited() {
			t.Error("a newer daemon started while the older one ran")
		}
		if p := int(browserPid.Load()); p != 0 && pidAlive(p) {
			t.Errorf("a newer daemon started while the older daemon's browser (pid %d) ran", p)
		}
		spawned.Add(1)
		runDaemonIn(t, dir, DaemonOptions{Idle: time.Minute, Grace: time.Minute, protocol: ProtocolVersion + 1})
		return nil
	}
}

// An older daemon asked to retire takes no new lease and exits only when
// its last lease ends, with 1 and with 3 clients holding one; the newer
// client says which clients it waits for, then starts its own daemon.
func TestRetireWaitsForTheLastLease(t *testing.T) {
	for _, n := range []int{1, 3} {
		t.Run(fmt.Sprintf("%d leases", n), func(t *testing.T) {
			exe := fakeBrowserExe(t)
			dir := localDir(t)
			old := runDaemonIn(t, dir, DaemonOptions{Idle: time.Minute, Grace: time.Minute})
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			var browserPid atomic.Int64
			holders := make([]*Client, n)
			for i := range holders {
				holders[i] = dialAs(ctx, t, dir, fmt.Sprintf("holder %d", i))
				rep, err := holders[i].Lease(ctx, DefaultProfile, false, exe)
				if err != nil {
					t.Fatal(err)
				}
				browserPid.Store(int64(rep.Pid))
			}
			idle := dialAs(ctx, t, dir, "idle client")
			asNewerClient(t, old)
			saved := retireWait
			retireWait = 20 * time.Second
			t.Cleanup(func() { retireWait = saved })
			var spawned atomic.Int32
			progress := make(chan string, 1)
			type result struct {
				c   *Client
				err error
			}
			got := make(chan result, 1)
			go func() {
				c, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: newerSpawn(t, old, &browserPid, &spawned), Name: "newer client", Progress: func(m string) { progress <- m }})
				got <- result{c, err}
			}()
			select {
			case m := <-progress:
				for i := range n {
					if !strings.Contains(m, fmt.Sprintf("holder %d", i)) {
						t.Errorf("the wait message does not name holder %d: %s", i, m)
					}
				}
				if strings.Contains(m, "idle client") {
					t.Errorf("the wait message names a client with no session: %s", m)
				}
			case r := <-got:
				t.Fatalf("Dial returned before any lease ended: %+v", r)
			}
			st, err := idle.Status(ctx)
			if err != nil || !st.Retiring {
				t.Fatalf("status while handing over: %+v, %v", st, err)
			}
			if _, err := idle.Lease(ctx, DefaultProfile, false, exe); err == nil || !strings.Contains(err.Error(), "handing over") {
				t.Fatalf("a new lease while handing over: %v", err)
			}
			for i, h := range holders {
				time.Sleep(50 * time.Millisecond)
				if old.exited() {
					t.Fatalf("the older daemon exited with %d leases left", n-i)
				}
				if i%2 == 0 {
					if err := h.Release(ctx, DefaultProfile); err != nil {
						t.Fatal(err)
					}
				} else {
					h.Close() // a client that exits ends its lease too
				}
			}
			r := <-got
			if r.err != nil {
				t.Fatal(r.err)
			}
			defer r.c.Close()
			if r.c.Daemon().Protocol != ProtocolVersion+1 || spawned.Load() != 1 || !old.exited() {
				t.Fatalf("after the hand-over: %+v, %d spawned", r.c.Daemon(), spawned.Load())
			}
			// The newer daemon leases as usual.
			if _, err := r.c.Lease(ctx, DefaultProfile, false, exe); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Leases racing a retire: each lease either lands before the daemon
// retires, and holds it up until released, or is refused. The daemon
// never exits while a lease it granted is held.
func TestRetireRacesNewLeases(t *testing.T) {
	exe := fakeBrowserExe(t)
	dir := localDir(t)
	old := runDaemonIn(t, dir, DaemonOptions{Idle: time.Minute, Grace: time.Minute})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const k = 6
	clients := make([]*Client, k)
	for i := range clients {
		clients[i] = dialAs(ctx, t, dir, fmt.Sprintf("racer %d", i))
	}
	// One lease before the retire, so the browser runs and its pid is
	// known.
	first := dialAs(ctx, t, dir, "first")
	rep, err := first.Lease(ctx, DefaultProfile, false, exe)
	if err != nil {
		t.Fatal(err)
	}
	var browserPid atomic.Int64
	browserPid.Store(int64(rep.Pid))
	asNewerClient(t, old)
	saved := retireWait
	retireWait = 20 * time.Second
	t.Cleanup(func() { retireWait = saved })
	var held atomic.Int32
	held.Store(1) // first's
	var spawned atomic.Int32
	spawnInner := newerSpawn(t, old, &browserPid, &spawned)
	spawn := func(d string) error {
		if n := held.Load(); n != 0 {
			t.Errorf("the older daemon exited while %d leases it granted were held", n)
		}
		return spawnInner(d)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	var granted, refused atomic.Int32
	for _, c := range clients {
		wg.Go(func() {
			<-start
			time.Sleep(time.Duration(rand.IntN(3000)) * time.Microsecond)
			_, err := c.Lease(ctx, DefaultProfile, false, exe)
			if err != nil {
				refused.Add(1)
				if !strings.Contains(err.Error(), "handing over") && !strings.Contains(err.Error(), "connection closed") {
					t.Errorf("lease: %v", err)
				}
				return
			}
			// Granted: the daemon must not exit until it is released,
			// which comes after held goes down again.
			held.Add(1)
			granted.Add(1)
			time.Sleep(time.Duration(rand.IntN(30)) * time.Millisecond)
			held.Add(-1)
			_ = c.Release(ctx, DefaultProfile)
		})
	}
	done := make(chan error, 1)
	go func() {
		c, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: spawn, Name: "newer client"})
		if err == nil {
			c.Close()
		}
		done <- err
	}()
	close(start)
	time.Sleep(time.Duration(rand.IntN(20)) * time.Millisecond)
	held.Add(-1)
	_ = first.Release(ctx, DefaultProfile)
	wg.Wait()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if spawned.Load() != 1 || granted.Load()+refused.Load() != k {
		t.Fatalf("%d spawned, %d granted, %d refused", spawned.Load(), granted.Load(), refused.Load())
	}
}

// A newer client that dies after asking for the retire: the daemon still
// takes no new lease, and still exits when its last lease ends.
func TestRetireRequesterDies(t *testing.T) {
	exe := fakeBrowserExe(t)
	dir := localDir(t)
	old := runDaemonIn(t, dir, DaemonOptions{Idle: time.Minute, Grace: time.Minute})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	holder := dialAs(ctx, t, dir, "holder")
	if _, err := holder.Lease(ctx, DefaultProfile, false, exe); err != nil {
		t.Fatal(err)
	}
	r := rawConn(t, dir)
	r.send(t, Request{Op: "hello", Hello: &Hello{Protocol: ProtocolVersion + 1, Name: "newer client that dies"}})
	if rep := r.send(t, Request{Op: "retire"}); rep.Error != "" || rep.Status == nil || !rep.Status.Retiring {
		t.Fatalf("retire: %+v", rep)
	}
	_ = r.c.Close()
	// A client of the daemon's own openbase that comes now waits for it to
	// go (Dial); one that asks for a lease anyway is refused.
	other := rawConn(t, dir)
	other.send(t, Request{Op: "hello", Hello: &Hello{Protocol: ProtocolVersion, Name: "later client"}})
	if rep := other.send(t, Request{Op: "lease", Profile: DefaultProfile, Browser: exe}); !strings.Contains(rep.Error, "handing over") {
		t.Fatalf("a new lease after the requester died: %+v", rep)
	}
	time.Sleep(100 * time.Millisecond)
	if old.exited() {
		t.Fatal("the daemon exited with a lease held")
	}
	if err := holder.Release(ctx, DefaultProfile); err != nil {
		t.Fatal(err)
	}
	select {
	case <-old.done:
	case <-time.After(15 * time.Second):
		t.Fatal("the retiring daemon did not exit after its last lease ended")
	}
}

// The wait is bounded: past it, Dial fails naming the clients that still
// hold leases, and the older daemon keeps handing over.
func TestRetireWaitTimesOut(t *testing.T) {
	exe := fakeBrowserExe(t)
	dir := localDir(t)
	old := runDaemonIn(t, dir, DaemonOptions{Idle: time.Minute, Grace: time.Minute})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	holder := dialAs(ctx, t, dir, "claude holder")
	if _, err := holder.Lease(ctx, DefaultProfile, false, exe); err != nil {
		t.Fatal(err)
	}
	asNewerClient(t, old)
	saved := retireWait
	retireWait = 400 * time.Millisecond
	t.Cleanup(func() { retireWait = saved })
	var said atomic.Int32
	start := time.Now()
	_, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: refuseSpawn, Progress: func(string) { said.Add(1) }})
	took := time.Since(start)
	if !errors.Is(err, ErrOlderDaemon) || !strings.Contains(err.Error(), "claude holder") || !strings.Contains(err.Error(), "openbase browser stop") {
		t.Fatalf("Dial: %v", err)
	}
	if took < retireWait || took > retireWait+3*time.Second {
		t.Fatalf("Dial waited %s, not about %s", took, retireWait)
	}
	if said.Load() != 1 {
		t.Fatalf("progress said %d times", said.Load())
	}
	st, err := holder.Status(ctx)
	if err != nil || !st.Retiring || old.exited() {
		t.Fatalf("after the wait: %+v, %v", st, err)
	}
}

// openbase browser stop ends the sessions and closes the browser before
// the socket goes.
func TestStopClosesSessions(t *testing.T) {
	exe := fakeBrowserExe(t)
	dir := localDir(t)
	td := runDaemonIn(t, dir, DaemonOptions{Idle: time.Minute, Grace: time.Minute})
	saved := daemonGone
	daemonGone = func(int) bool { return td.exited() }
	t.Cleanup(func() { daemonGone = saved })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	holder := dialAs(ctx, t, dir, "holder")
	rep, err := holder.Lease(ctx, DefaultProfile, false, exe)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := Stop(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "1 session ended") || pidAlive(rep.Pid) || !td.exited() {
		t.Fatalf("Stop: %q; browser alive %v; exited %v", msg, pidAlive(rep.Pid), td.exited())
	}
}
