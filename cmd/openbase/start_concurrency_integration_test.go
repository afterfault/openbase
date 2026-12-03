// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// startOutcome is one session_create an agent made.
type startOutcome struct {
	took time.Duration
	err  string
}

// createAndRelease is one agent's session_create then session_release, as
// an outcome instead of a test failure, so many can run at once.
func createAndRelease(ctx context.Context, a agent) startOutcome {
	start := time.Now()
	call := func(name string) (string, error) {
		c, cancel := context.WithTimeout(ctx, 4*time.Minute)
		defer cancel()
		res, err := a.cs.CallTool(c, &sdk.CallToolParams{Name: name, Arguments: map[string]any{}})
		if err != nil {
			return "", err
		}
		s, _ := text(res)
		if res.IsError {
			return s, fmt.Errorf("%s", s)
		}
		return s, nil
	}
	if _, err := call("session_create"); err != nil {
		return startOutcome{took: time.Since(start), err: "session_create: " + err.Error()}
	}
	took := time.Since(start)
	if _, err := call("session_release"); err != nil {
		return startOutcome{took: took, err: "session_release: " + err.Error()}
	}
	return startOutcome{took: took}
}

// TestSessionCreateUnderConcurrency is what agents do to a shared server:
// nine session_create calls at once (the burst one agent run sent), then
// a run of create/release cycles four at a time, with the server's
// default admission and start settings. Every create must start a browser.
func TestSessionCreateUnderConcurrency(t *testing.T) {
	t.Setenv("OPENBASE_TEST_DEFAULT_CONCURRENCY", "20")
	t.Setenv("OPENBASE_MAX_SESSIONS", envOr("OPENBASE_MAX_SESSIONS", "auto"))
	t.Setenv("OPENBASE_MAX_STARTING", envOr("OPENBASE_MAX_STARTING", "auto"))
	t.Setenv("OPENBASE_WARM_POOL_SIZE", envOr("OPENBASE_WARM_POOL_SIZE", "3"))
	t.Setenv("OPENBASE_TEST_SESSION_MEMORY", envOr("OPENBASE_TEST_SESSION_MEMORY", "2g"))
	t.Setenv("OPENBASE_TEST_SESSION_START_TIMEOUT", envOr("OPENBASE_TEST_SESSION_START_TIMEOUT", "90s"))
	f := newStack(t)

	var (
		mu       sync.Mutex
		outcomes []startOutcome
	)
	record := func(o startOutcome) {
		mu.Lock()
		outcomes = append(outcomes, o)
		mu.Unlock()
	}

	const burst = 9
	agents := make([]agent, burst)
	for i := range agents {
		agents[i] = connectHTTP(t, f, f.key)
	}
	var wg sync.WaitGroup
	for _, a := range agents {
		wg.Go(func() { record(createAndRelease(t.Context(), a)) })
	}
	wg.Wait()

	cycles := envInt(t, "OPENBASE_TEST_START_CYCLES", 32)
	const workers = 4
	next := make(chan int)
	for range workers {
		a := connectHTTP(t, f, f.key)
		wg.Go(func() {
			for range next {
				record(createAndRelease(t.Context(), a))
			}
		})
	}
	for i := range cycles {
		next <- i
	}
	close(next)
	wg.Wait()

	var failed []string
	var slowest time.Duration
	for _, o := range outcomes {
		slowest = max(slowest, o.took)
		if o.err != "" {
			failed = append(failed, o.err)
		}
	}
	t.Logf("%d session_create calls (%d at once, then %d four at a time): %d failed, slowest create %s",
		len(outcomes), burst, cycles, len(failed), slowest.Round(time.Millisecond))
	if len(failed) > 0 {
		t.Fatalf("%d of %d creates failed:\n%s", len(failed), len(outcomes), strings.Join(failed, "\n"))
	}
}
