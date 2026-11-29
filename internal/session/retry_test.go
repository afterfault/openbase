// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

// removals is a runtime that records Remove and can fail it.
type removals struct {
	runtime.Runtime
	removed []string
	fail    bool
}

func (r *removals) Remove(_ context.Context, id string) error {
	if r.fail {
		return errors.New("daemon busy")
	}
	r.removed = append(r.removed, id)
	return nil
}

func TestRetryStart(t *testing.T) {
	daemon := errors.New("Error response from daemon: OCI runtime create failed")
	failed := runtime.Instance{ID: "c1"}
	for _, tc := range []struct {
		name     string
		err      error
		left     time.Duration
		released bool
		rmFails  bool
		want     bool
		removed  int
	}{
		{name: "a fast daemon error is retried after removing the container", err: daemon, left: 25 * time.Second, want: true, removed: 1},
		{name: "a refused setting is not", err: fmt.Errorf("x: %w", runtime.ErrUnsupported), left: 25 * time.Second},
		{name: "a start that used up the timeout is not", err: daemon, left: 2 * time.Second},
		{name: "a released session is not", err: daemon, left: 25 * time.Second, released: true},
		{name: "a container that cannot be removed is not", err: daemon, left: 25 * time.Second, rmFails: true},
		{name: "a start that worked is not", left: 25 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := &removals{fail: tc.rmFails}
			s := &Service{rt: rt, logger: slog.New(slog.DiscardHandler)}
			ctx, cancel := context.WithTimeout(t.Context(), tc.left)
			defer cancel()
			l := &live{release: tc.released}
			if got := s.retryStart(ctx, l, store.Session{ID: "s1"}, failed, tc.err); got != tc.want {
				t.Fatalf("retryStart = %v, want %v", got, tc.want)
			}
			if len(rt.removed) != tc.removed {
				t.Fatalf("removed %v, want %d removal(s)", rt.removed, tc.removed)
			}
		})
	}
}

func TestStartDetail(t *testing.T) {
	if d := startDetail(errors.New("Error response from daemon: unknown or invalid runtime name: nope")); d != "could not start session container: Error response from daemon: unknown or invalid runtime name: nope" {
		t.Fatal(d)
	}
	if d := startDetail(fmt.Errorf("create: %w", context.DeadlineExceeded)); !strings.Contains(d, "OPENBASE_SESSION_START_TIMEOUT") {
		t.Fatal(d)
	}
	if d := startDetail(errors.New(strings.Repeat("x", 1000))); len(d) > 400 {
		t.Fatalf("detail of %d bytes", len(d))
	}
}
