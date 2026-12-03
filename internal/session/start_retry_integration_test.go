// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

// slowStarts is a runtime on a host too busy to start browsers in time: its
// first sandboxes fail in a chosen way, the later ones start.
type slowStarts struct {
	fault         string        // hang, unhealthy or exit
	faulty        int           // how many starts fail
	delay         time.Duration // how long every start takes, when set
	healthy, sick string        // agent URLs: ready, and never ready

	mu        sync.Mutex
	starts    int
	sandboxes map[string]runtime.Instance
	removed   []string
}

func (f *slowStarts) Ping(context.Context) error { return nil }

func (f *slowStarts) Start(ctx context.Context, l runtime.Launch) (runtime.Instance, error) {
	f.mu.Lock()
	f.starts++
	n := f.starts
	i := runtime.Instance{ID: fmt.Sprintf("sandbox-%d", n), SessionID: l.SessionID, Running: true, AgentURL: f.healthy}
	if n <= f.faulty {
		i.AgentURL = f.sick
	}
	f.sandboxes[i.ID] = i
	f.mu.Unlock()
	if n <= f.faulty && f.fault == "hang" {
		// The container exists but the start never returns in time, so
		// the control plane never learns its ID.
		<-ctx.Done()
		return runtime.Instance{}, fmt.Errorf("start sandbox: %w", ctx.Err())
	}
	if f.delay > 0 {
		select {
		case <-ctx.Done():
			return runtime.Instance{}, fmt.Errorf("start sandbox: %w", ctx.Err())
		case <-time.After(f.delay):
		}
	}
	return i, nil
}

func (f *slowStarts) Inspect(_ context.Context, id string) (runtime.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i, ok := f.sandboxes[id]
	if !ok {
		return runtime.Instance{}, contract.ErrNotFound
	}
	if f.fault == "exit" && i.AgentURL == f.sick {
		i.Running, i.ExitCode = false, contract.AgentExitBrowserStart
	}
	return i, nil
}

func (f *slowStarts) List(context.Context) ([]runtime.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []runtime.Instance
	for _, i := range f.sandboxes {
		out = append(out, i)
	}
	return out, nil
}

func (f *slowStarts) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.sandboxes[id]; !ok {
		return contract.ErrNotFound
	}
	delete(f.sandboxes, id)
	f.removed = append(f.removed, id)
	return nil
}

// noGateway stands in for the client gateway: there are no clients.
type noGateway struct{ http.Handler }

func (noGateway) CloseSession(string, contract.DisconnectReason) {}
func (noGateway) ActiveConnections(string) int                   { return 0 }

func (f *slowStarts) Watch(ctx context.Context, _ func(runtime.Event)) error {
	<-ctx.Done()
	return nil
}

// A create on a busy host gets a fresh sandbox when its first one misses the
// start deadline, never answers its health check, or exits while starting.
// With one attempt (how creates worked before OPENBASE_SESSION_START_ATTEMPTS)
// the same create fails.
func TestCreateRetriesASandboxThatDidNotStart(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, err := db.CreateProject(t.Context(), "busy-host", 10)
	if err != nil {
		t.Fatal(err)
	}
	healthy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer healthy.Close()
	sick := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer sick.Close()
	prev := startBackoff
	startBackoff = func(int) time.Duration { return 10 * time.Millisecond }
	t.Cleanup(func() { startBackoff = prev })

	for _, fault := range []string{"hang", "unhealthy", "exit"} {
		for _, attempts := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/%d attempts", fault, attempts), func(t *testing.T) {
				rt := &slowStarts{fault: fault, faulty: 1, healthy: healthy.URL, sick: sick.URL, sandboxes: map[string]runtime.Instance{}}
				cfg := config.Config{StartTimeout: 1500 * time.Millisecond, Starts: config.Starts{Attempts: attempts}, Replica: config.Replica{ID: "r1"}}
				svc := New(t.Context(), cfg, db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
				svc.gateway = noGateway{}
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				r, err := svc.Create(ctx, store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, KeepAlive: true})
				if attempts == 1 {
					var se StartError
					if !errors.As(err, &se) || !se.Retryable {
						t.Fatalf("one attempt: want a retryable start error, got %v (status %s)", err, r.Status)
					}
					return
				}
				if err != nil || r.Status != store.Running {
					t.Fatalf("create: %v (status %s)", err, r.Status)
				}
				rt.mu.Lock()
				starts, removed := rt.starts, slices.Clone(rt.removed)
				rt.mu.Unlock()
				if starts != 2 || !slices.Contains(removed, "sandbox-1") {
					t.Fatalf("starts %d, removed %v: want 2 starts and the failed sandbox removed", starts, removed)
				}
				if _, err := svc.Release(ctx, project, r.ID); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// Attempts run out: the create fails, says how many sandboxes it tried, and
// leaves none behind.
func TestCreateGivesUpAfterItsAttempts(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, err := db.CreateProject(t.Context(), "busy-host", 10)
	if err != nil {
		t.Fatal(err)
	}
	prev := startBackoff
	startBackoff = func(int) time.Duration { return 10 * time.Millisecond }
	t.Cleanup(func() { startBackoff = prev })
	rt := &slowStarts{fault: "hang", faulty: 5, sandboxes: map[string]runtime.Instance{}}
	cfg := config.Config{StartTimeout: time.Second, Starts: config.Starts{Attempts: 3}, Replica: config.Replica{ID: "r1"}}
	svc := New(t.Context(), cfg, db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noGateway{}
	_, err = svc.Create(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, KeepAlive: true})
	var se StartError
	if !errors.As(err, &se) || !strings.Contains(se.Detail, "after 3 attempts") {
		t.Fatalf("want a start error naming 3 attempts, got %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		rt.mu.Lock()
		left, starts := len(rt.sandboxes), rt.starts
		rt.mu.Unlock()
		if left == 0 && starts == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d starts, %d sandboxes left", starts, left)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A host that starts every sandbox a little slower than the start timeout
// allows (a busy Docker daemon, a cold disk): a retry with the same timeout
// misses its deadline the same way, so each retry gets twice the time of the
// attempt before it, up to OPENBASE_SESSION_START_TIMEOUT_MAX. With no room
// to grow, the same create still fails, and says so.
func TestCreateRetryGetsMoreTimeOnASlowHost(t *testing.T) {
	db, _ := storetest.Postgres(t)
	project, err := db.CreateProject(t.Context(), "slow-host", 10)
	if err != nil {
		t.Fatal(err)
	}
	healthy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer healthy.Close()
	prev := startBackoff
	startBackoff = func(int) time.Duration { return 10 * time.Millisecond }
	t.Cleanup(func() { startBackoff = prev })

	for _, most := range []time.Duration{4 * time.Second, time.Second} {
		t.Run(fmt.Sprintf("timeout max %s", most), func(t *testing.T) {
			rt := &slowStarts{delay: 1200 * time.Millisecond, healthy: healthy.URL, sandboxes: map[string]runtime.Instance{}}
			cfg := config.Config{StartTimeout: time.Second, Starts: config.Starts{Attempts: 2, TimeoutMax: most}, Replica: config.Replica{ID: "r1"}}
			svc := New(t.Context(), cfg, db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
			svc.gateway = noGateway{}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			r, err := svc.Create(ctx, store.CreateParams{ProjectID: project, Region: "us-west-2", Timeout: 300, KeepAlive: true})
			rt.mu.Lock()
			starts := rt.starts
			rt.mu.Unlock()
			if most == cfg.StartTimeout {
				var se StartError
				if !errors.As(err, &se) || !strings.Contains(se.Detail, "after 2 attempts") || !strings.Contains(se.Detail, "OPENBASE_SESSION_START_TIMEOUT") {
					t.Fatalf("fixed timeout: want a start error naming the attempts and the setting, got %v (status %s)", err, r.Status)
				}
				return
			}
			if err != nil || r.Status != store.Running {
				t.Fatalf("create on a slow host: %v (status %s, %d starts)", err, r.Status, starts)
			}
			if starts != 2 {
				t.Fatalf("%d starts, want 2: the first misses its deadline, the second has twice as long", starts)
			}
			if _, err := svc.Release(ctx, project, r.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}
