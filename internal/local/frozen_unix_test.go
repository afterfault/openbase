// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package local

import (
	"context"
	"syscall"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

func shorten(t *testing.T, v *time.Duration, d time.Duration) {
	t.Helper()
	old := *v
	*v = d
	t.Cleanup(func() { *v = old })
}

// frozenBrowser leases a real browser from a new daemon, connects to it and
// freezes it (SIGSTOP: alive, pipe open, no answers).
func frozenBrowser(ctx context.Context, t *testing.T) (dir, chrome string, rep Reply, b *browser.Browser) {
	t.Helper()
	chrome = testChrome(t)
	dir, _ = startDaemon(t, DaemonOptions{Grace: 200 * time.Millisecond, Idle: time.Minute})
	c, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: noSpawn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if rep, err = c.Lease(ctx, DefaultProfile, false, chrome); err != nil {
		t.Fatal(err)
	}
	if b, err = browser.ConnectContext(ctx, "c", rep.Endpoint, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	if err := syscall.Kill(rep.Pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	return dir, chrome, rep, b
}

// A new session must not be handed a browser that stopped answering: every
// session after it would fail too, until someone killed the browser.
func TestLeaseReplacesAFrozenBrowser(t *testing.T) {
	shorten(t, &leaseAnswerWait, 500*time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	dir, chrome, old, _ := frozenBrowser(ctx, t)
	c, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: noSpawn})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rep, err := c.Lease(ctx, DefaultProfile, false, chrome)
	if err != nil {
		t.Fatalf("lease with a frozen browser running: %v", err)
	}
	if rep.Pid == old.Pid {
		t.Fatal("the new session got the frozen browser")
	}
	b, err := browser.ConnectContext(ctx, "c", rep.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := b.Navigate(ctx, "", "data:text/html,<h1>ok</h1>", 20*time.Second); err != nil {
		t.Fatalf("navigate in the new browser: %v", err)
	}
}

// A call already waiting on a browser that freezes ends with an error once
// the daemon notices, instead of hanging.
func TestWatchEndsCallsOnAFrozenBrowser(t *testing.T) {
	shorten(t, &watchEvery, 200*time.Millisecond)
	shorten(t, &watchAnswerWait, 700*time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	_, _, _, b := frozenBrowser(ctx, t)
	start := time.Now()
	_, err := b.Navigate(ctx, "", "data:text/html,<h1>ok</h1>", 50*time.Second)
	if err == nil {
		t.Fatal("a frozen browser navigated")
	}
	if took := time.Since(start); took > 25*time.Second {
		t.Fatalf("the call hung for %s: %v", took, err)
	}
}
