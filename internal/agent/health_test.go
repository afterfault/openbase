// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

func healthRequest(query string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, contract.AgentPathHealth+query, nil)
	r.Header.Set("Authorization", "Bearer tok")
	return r
}

func TestHealthWaitsForReadiness(t *testing.T) {
	a := &api{auth: sha256.Sum256([]byte("Bearer tok")), started: make(chan struct{})}

	// Without ?wait=1 the answer is immediate.
	start := time.Now()
	w := httptest.NewRecorder()
	a.ServeHTTP(w, healthRequest(""))
	if w.Code != 503 || time.Since(start) > 200*time.Millisecond {
		t.Fatalf("plain health: %d after %v", w.Code, time.Since(start))
	}

	// With ?wait=1 and no readiness, it gives up at the limit.
	start = time.Now()
	w = httptest.NewRecorder()
	a.ServeHTTP(w, healthRequest("?wait=1"))
	if elapsed := time.Since(start); w.Code != 503 || elapsed < healthWaitLimit-50*time.Millisecond || elapsed > healthWaitLimit+500*time.Millisecond {
		t.Fatalf("wait without readiness: %d after %v", w.Code, elapsed)
	}

	// A client that goes away stops the wait.
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(30*time.Millisecond, cancel)
	start = time.Now()
	if v := a.awaitReady(healthRequest("?wait=1").WithContext(ctx)); v != nil || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("canceled wait: %v after %v", v, time.Since(start))
	}

	// Readiness during the wait releases it at once.
	want := &browserVersion{Endpoint: "ws://127.0.0.1:9222/devtools/browser/x"}
	time.AfterFunc(40*time.Millisecond, func() { a.markReady(want) })
	start = time.Now()
	if v := a.awaitReady(healthRequest("?wait=1")); v != want || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("ready during wait: %v after %v", v, time.Since(start))
	}
	a.markReady(want) // a second call must not panic on the closed channel
}

func TestHealthWaitNeedsAuth(t *testing.T) {
	a := &api{auth: sha256.Sum256([]byte("Bearer tok")), started: make(chan struct{})}
	r := healthRequest("?wait=1")
	r.Header.Set("Authorization", "Bearer wrong")
	start := time.Now()
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	if w.Code != 401 || time.Since(start) > 200*time.Millisecond {
		t.Fatalf("unauthenticated wait: %d after %v", w.Code, time.Since(start))
	}
}

func TestWaitForBacksOff(t *testing.T) {
	calls := 0
	start := time.Now()
	ok := waitFor(context.Background(), nil, func() bool { calls++; return calls == 3 })
	// Two misses cost 5 + 10 ms; the old fixed 75 ms tick took 150 ms.
	if !ok || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("waitFor: ok=%v after %v", ok, time.Since(start))
	}
	done := make(chan struct{})
	close(done)
	if waitFor(context.Background(), done, func() bool { return false }) {
		t.Fatal("waitFor succeeded after the process exited")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if waitFor(ctx, nil, func() bool { return false }) {
		t.Fatal("waitFor succeeded after cancel")
	}
}
