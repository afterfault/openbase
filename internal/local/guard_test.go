// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package local

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

// The safe-action interceptor's connection is never cut off for lagging,
// as other clients are: a stalled interceptor stalls the browser instead.
// When its connection drops, the daemon kills the browser.
func TestGuardConnection(t *testing.T) {
	chrome := testChrome(t)
	old := clientQueue
	// A burst of unread events cuts off an ordinary client, and with a
	// queue this small the interceptor's fills within a few tabs. Only the
	// interceptor gets it: the queue goes back once the lease, which
	// attaches the interceptor, is done.
	clientQueue = 32
	t.Cleanup(func() { clientQueue = old })

	conns := make(chan net.Conn, 1)
	var kills atomic.Int32
	dir, _ := startDaemon(t, DaemonOptions{Grace: time.Second, Idle: time.Minute,
		Guard: func(_ context.Context, _ string, conn net.Conn, _ func()) (func(), error) {
			// Ask for an event per target, then read nothing for now.
			if _, err := conn.Write([]byte("{\"id\":1,\"method\":\"Target.setDiscoverTargets\",\"params\":{\"discover\":true}}\x00")); err != nil {
				return nil, err
			}
			conns <- conn
			return func() { kills.Add(1); _ = conn.Close() }, nil
		}})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	c, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: noSpawn})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rep, err := c.Lease(ctx, DefaultProfile, false, chrome)
	if err != nil {
		t.Fatal(err)
	}
	// The test's own client below reads all the time, but when the
	// interceptor reads again it gets everything the browser sent during
	// the stall (its tabs' lifecycle events) at once, faster than the
	// daemon relays it: with 32 slots a slow machine cut it off for lagging.
	clientQueue = old
	guard := <-conns
	// The interceptor reads, except while stalled.
	var created atomic.Int32
	var stalled sync.Mutex
	go func() {
		r := bufio.NewReader(guard)
		for {
			stalled.Lock()
			stalled.Unlock() //nolint:staticcheck // waits while the test stalls the reader
			m, err := r.ReadBytes(0)
			if err != nil {
				return
			}
			var e struct{ Method string }
			if json.Unmarshal(m[:len(m)-1], &e) == nil && e.Method == "Target.targetCreated" {
				created.Add(1)
			}
		}
	}()
	b, err := browser.ConnectContext(ctx, "c", rep.Endpoint, nil)
	if err != nil {
		t.Fatalf("connect: %v (interceptor stopped %d, browser alive %v)", err, kills.Load(), processAlive(rep.Pid))
	}
	defer b.Close()
	before := created.Load()
	stalled.Lock()

	// Sixty tabs make far more events than the queue holds, while the
	// interceptor reads none.
	const tabs = 60
	opened := make(chan error, 1)
	go func() {
		for range tabs {
			if _, err := b.NewTab(ctx, "about:blank"); err != nil {
				opened <- err
				return
			}
		}
		opened <- nil
	}()
	time.Sleep(3 * time.Second)
	select {
	case err := <-opened:
		t.Fatalf("the tabs opened while the interceptor read nothing (%v): its queue never filled", err)
	default:
		// The browser waits for the interceptor.
	}
	stalled.Unlock()
	select {
	case err := <-opened:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Minute):
		t.Fatal("the tabs did not open once the interceptor read again")
	}
	time.Sleep(500 * time.Millisecond)
	if !processAlive(rep.Pid) || created.Load()-before < tabs || kills.Load() != 0 {
		t.Fatalf("after lagging: browser alive %v, interceptor saw %d of %d new tabs, stopped %d", processAlive(rep.Pid), created.Load()-before, tabs, kills.Load())
	}

	// The interceptor's connection drops: the browser goes, and the
	// other client's connection with it.
	_ = guard.Close()
	deadline := time.Now().Add(10 * time.Second)
	for processAlive(rep.Pid) {
		if time.Now().After(deadline) {
			t.Fatalf("browser %d still runs after its interceptor dropped", rep.Pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := b.Evaluate(ctx, "", "1"); err == nil || strings.Contains(err.Error(), "no tab") {
		t.Logf("evaluate after the drop: %v", err)
	}
}
