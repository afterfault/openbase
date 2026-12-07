// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testDaemon is a daemon run in the test's own process; done closes when
// RunDaemon has returned (its browsers closed, its socket gone).
type testDaemon struct {
	done chan struct{}
	err  error
}

func (td *testDaemon) exited() bool {
	select {
	case <-td.done:
		return true
	default:
		return false
	}
}

// localDir is a short temporary local directory (socket paths are short).
func localDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "obh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// runDaemonIn runs a daemon on dir until the test ends.
func runDaemonIn(t *testing.T, dir string, o DaemonOptions) *testDaemon {
	t.Helper()
	o.Dir = dir
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	o.Ready = func() { close(ready) }
	td := &testDaemon{done: make(chan struct{})}
	go func() {
		td.err = RunDaemon(ctx, o)
		close(td.done)
	}()
	select {
	case <-ready:
	case <-td.done:
		cancel()
		t.Fatalf("daemon: %v", td.err)
	}
	t.Cleanup(func() {
		cancel()
		<-td.done
	})
	return td
}

// asNewerClient makes this process's clients speak a newer protocol than
// its daemons do by default, and has waits for daemon to go look at it.
func asNewerClient(t *testing.T, daemon *testDaemon) {
	t.Helper()
	savedProto, savedGone := clientProtocol, daemonGone
	clientProtocol = ProtocolVersion + 1
	daemonGone = func(int) bool { return daemon.exited() }
	t.Cleanup(func() { clientProtocol, daemonGone = savedProto, savedGone })
}

func refuseSpawn(string) error { return errors.New("the test does not start a daemon here") }

func dialAs(ctx context.Context, t *testing.T, dir, name string) *Client {
	t.Helper()
	c, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: refuseSpawn, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// Hello: the client learns the daemon's protocol and version, and the
// daemon lists the client by the name it gave.
func TestHelloNegotiation(t *testing.T) {
	dir := localDir(t)
	runDaemonIn(t, dir, DaemonOptions{Idle: time.Minute})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c := dialAs(ctx, t, dir, "test client")
	if h := c.Daemon(); h.Protocol != ProtocolVersion || h.Version == "" || h.Pid != os.Getpid() || h.Retiring {
		t.Fatalf("daemon hello: %+v", h)
	}
	st, err := c.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Protocol != ProtocolVersion || st.Retiring || len(st.Attached) != 1 || st.Attached[0].Name != "test client" || !st.Attached[0].Self || st.Attached[0].Protocol != ProtocolVersion {
		t.Fatalf("status: %+v", st)
	}
	// A name with control characters is cleaned before anyone prints it.
	raw := rawConn(t, dir)
	raw.send(t, Request{Op: "hello", Hello: &Hello{Protocol: ProtocolVersion, Name: "evil\x1b[2Jname\n"}})
	st, err = c.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range st.Attached {
		found = found || a.Name == "evil[2Jname"
	}
	if !found {
		t.Fatalf("the raw client's name was not cleaned: %+v", st.Attached)
	}
}

// An older client never retires a newer daemon: it uses it, as before.
func TestOlderClientKeepsNewerDaemon(t *testing.T) {
	dir := localDir(t)
	td := runDaemonIn(t, dir, DaemonOptions{Idle: time.Minute, protocol: ProtocolVersion + 1})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c := dialAs(ctx, t, dir, "older client")
	if h := c.Daemon(); h.Protocol != ProtocolVersion+1 {
		t.Fatalf("daemon hello: %+v", h)
	}
	if _, err := c.do(ctx, Request{Op: "retire"}); err == nil || !strings.Contains(err.Error(), "only a client of a newer openbase") {
		t.Fatalf("an older client's retire: %v", err)
	}
	st, err := c.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Retiring || td.exited() {
		t.Fatalf("the newer daemon retired for an older client: %+v", st)
	}
}

func TestSameProtocolClientDoesNotRetire(t *testing.T) {
	dir := localDir(t)
	td := runDaemonIn(t, dir, DaemonOptions{Idle: time.Minute})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c := dialAs(ctx, t, dir, "same client")
	if _, err := c.do(ctx, Request{Op: "retire"}); err == nil {
		t.Fatal("a client of the same openbase retired the daemon")
	}
	again := dialAs(ctx, t, dir, "another")
	st, err := again.Status(ctx)
	if err != nil || st.Retiring || td.exited() {
		t.Fatalf("status %+v, %v", st, err)
	}
}

// With no lease held, an older daemon hands over at once: it exits, and the
// newer client starts its own. A client connected without a lease does
// not hold it up.
func TestRetireWithNoLeases(t *testing.T) {
	dir := localDir(t)
	old := runDaemonIn(t, dir, DaemonOptions{Idle: time.Minute})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	idle := dialAs(ctx, t, dir, "idle older client")
	asNewerClient(t, old)
	var spawned atomic.Int32
	spawn := func(d string) error {
		if !old.exited() {
			t.Error("started a daemon while the older one ran")
		}
		spawned.Add(1)
		runDaemonIn(t, d, DaemonOptions{Idle: time.Minute, protocol: ProtocolVersion + 1})
		return nil
	}
	c, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: spawn, Name: "newer client"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if h := c.Daemon(); h.Protocol != ProtocolVersion+1 || spawned.Load() != 1 {
		t.Fatalf("after the hand-over: %+v, %d spawned", h, spawned.Load())
	}
	if _, err := idle.Status(ctx); err == nil || idle.Alive() {
		t.Fatalf("the older daemon's idle client still talks to it: %v", err)
	}
}

// A daemon that accepts the connection but never answers is not waited
// for as if it were stopping: Dial fails at once, saying so.
func TestDaemonDoesNotAnswer(t *testing.T) {
	dir := localDir(t)
	ln, err := net.Listen("unix", mustSocket(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	saved := helloWait
	helloWait = 200 * time.Millisecond
	t.Cleanup(func() { helloWait = saved })
	start := time.Now()
	_, err = Dial(t.Context(), ClientOptions{Dir: dir, Spawn: refuseSpawn})
	if err == nil || !strings.Contains(err.Error(), "did not answer") || time.Since(start) > 3*time.Second {
		t.Fatalf("Dial after %s: %v", time.Since(start), err)
	}
}

// A daemon from before the hello exchange cannot hand over: Dial says what
// to restart, and starts nothing; with NoSpawn it connects, to look.
func TestPreHelloDaemon(t *testing.T) {
	dir := localDir(t)
	fakeOldDaemon(t, dir, 4242, 3)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	start := time.Now()
	_, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: func(string) error {
		t.Error("started a daemon beside one from before the hello exchange")
		return nil
	}})
	if !errors.Is(err, ErrOlderDaemon) {
		t.Fatalf("Dial: %v", err)
	}
	for _, want := range []string{"pid 4242", "cannot hand over", "Restart the apps that run openbase mcp", "a minute after its last client leaves"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the message lacks %q: %v", want, err)
		}
	}
	if canSignalStop != strings.Contains(err.Error(), "openbase browser stop") {
		t.Errorf("the message offers browser stop where it cannot (or not where it can): %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("Dial waited %s for a daemon that cannot hand over", time.Since(start))
	}
	c, err := Dial(ctx, ClientOptions{Dir: dir, NoSpawn: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.Daemon().Protocol != 0 {
		t.Fatalf("hello from a daemon that has none: %+v", c.Daemon())
	}
	if st, err := c.Status(ctx); err != nil || st.Pid != 4242 {
		t.Fatalf("status: %+v, %v", st, err)
	}
}

// openbase browser stop ends a daemon at once.
func TestStopDaemon(t *testing.T) {
	dir := localDir(t)
	td := runDaemonIn(t, dir, DaemonOptions{Idle: time.Minute})
	saved := daemonGone
	daemonGone = func(int) bool { return td.exited() }
	t.Cleanup(func() { daemonGone = saved })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	other := dialAs(ctx, t, dir, "other client")
	msg, err := Stop(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !td.exited() || !strings.Contains(msg, "stopped the local browser daemon") || !strings.Contains(msg, "0 sessions ended") {
		t.Fatalf("Stop: %q, exited %v", msg, td.exited())
	}
	if _, err := other.Status(ctx); err == nil {
		t.Fatal("a client still talks to the stopped daemon")
	}
	if msg, err := Stop(ctx, dir); err != nil || msg != "no local browser daemon is running" {
		t.Fatalf("Stop with none running: %q, %v", msg, err)
	}
}

// raw is a connection that sends requests by hand.
type raw struct {
	c net.Conn
	r *bufio.Reader
}

func rawConn(t *testing.T, dir string) *raw {
	t.Helper()
	sockets, err := socketPaths(dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("unix", sockets[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return &raw{c: c, r: bufio.NewReader(c)}
}

func (r *raw) send(t *testing.T, req Request) Reply {
	t.Helper()
	b, _ := json.Marshal(req)
	if _, err := r.c.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	line, err := r.r.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var rep Reply
	if err := json.Unmarshal(line, &rep); err != nil {
		t.Fatal(err)
	}
	return rep
}

// fakeOldDaemon answers on dir's socket as a daemon from before the hello
// exchange does: status, and "unknown op" for anything it does not know.
func fakeOldDaemon(t *testing.T, dir string, pid, clients int) {
	t.Helper()
	sockets, err := socketPaths(dir)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sockets[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				r, enc := bufio.NewReader(c), json.NewEncoder(c)
				for {
					line, err := r.ReadBytes('\n')
					if err != nil {
						return
					}
					var req Request
					_ = json.Unmarshal(line, &req)
					rep := Reply{Error: "unknown op " + req.Op}
					if req.Op == "status" {
						rep = Reply{Status: &Status{Pid: pid, Socket: sockets[0], Clients: clients, Browsers: []Instance{}}}
					}
					if enc.Encode(rep) != nil {
						return
					}
				}
			}()
		}
	}()
}
