// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"strings"
	"testing"
	"time"
)

// A sandbox that cannot start fails its create with the reason, after one
// retry, and leaves no container behind.
func TestStartFailureSaysWhy(t *testing.T) {
	t.Setenv("OPENBASE_DOCKER_RUNTIME", "openbase-no-such-runtime")
	f := newStack(t)
	start := time.Now()
	r := f.json(t.Context(), "POST", "/v1/sessions", f.key, "{}")
	took := time.Since(start)
	if r.status != 503 {
		t.Fatalf("create answered %d: %s", r.status, r.data)
	}
	msg := string(r.data)
	if !strings.Contains(msg, "browser failed to start: could not start session container") || !strings.Contains(msg, "openbase-no-such-runtime") {
		t.Fatalf("the 503 does not say why: %s", msg)
	}
	if took > 20*time.Second {
		t.Fatalf("a create that cannot start took %s to fail", took)
	}
	t.Logf("failed in %s: %s", took.Round(time.Millisecond), msg)
	waitFor(t, "no session containers", 30*time.Second, func() bool { return len(containerNames(t, f.network)) == 0 })
}
