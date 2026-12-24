// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// When the local browser cannot start, the calls that waited for it fail
// together with the one that tried. They used to try one after the other, so
// the last of many waited for all the others.
func TestCallsWaitingForTheLocalBrowserFailTogether(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBASE_CHROME", exe) // any file: it never starts
	var spawns atomic.Int32
	l, err := newLocal(LocalOptions{Dir: t.TempDir(), Mode: ModeLocal, Spawn: func(string) error {
		spawns.Add(1)
		time.Sleep(300 * time.Millisecond)
		return errors.New("no daemon today")
	}})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			if _, _, err := l.browser(t.Context(), ""); err == nil {
				t.Error("a browser came out of a daemon that does not start")
			}
		})
	}
	wg.Wait()
	if n := spawns.Load(); n > 3 {
		t.Errorf("%d tries for 40 waiting calls", n)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("40 calls took %s to fail", took)
	}
	// A later call tries again.
	before := spawns.Load()
	_, _, _ = l.browser(t.Context(), "")
	if spawns.Load() == before {
		t.Error("a call after the failure did not try again")
	}
	// A caller that gives up does not wait its turn.
	l.opening <- struct{}{}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := l.browser(gone, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled call: %v", err)
	}
}
