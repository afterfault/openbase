// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package session

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store/storetest"
)

// claimingSandboxes is a runtime where a claim finishes between the pool
// manager's List and its read of the warm rows: List still shows the
// sandbox as pooled, Inspect shows it renamed for its session.
type claimingSandboxes struct {
	fakeSandboxes
	now map[string]runtime.Instance
}

func (c *claimingSandboxes) Inspect(_ context.Context, id string) (runtime.Instance, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now[id], nil
}

// The pool manager must not remove a sandbox a session claimed while it was
// reconciling; a pooled sandbox with no row is still removed.
func TestReconcileKeepsASandboxClaimedMeanwhile(t *testing.T) {
	db, _ := storetest.Postgres(t)
	claimed := runtime.Instance{ID: "c-claimed", Pool: "default", WarmID: "w-claimed", Running: true}
	orphan := runtime.Instance{ID: "c-orphan", Pool: "default", WarmID: "w-orphan", Running: true}
	rt := &claimingSandboxes{fakeSandboxes: fakeSandboxes{list: []runtime.Instance{claimed, orphan}}, now: map[string]runtime.Instance{
		claimed.ID: {ID: claimed.ID, SessionID: "s1", Running: true},
		orphan.ID:  orphan,
	}}
	svc := New(t.Context(), config.Config{}, db, rt, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	var starts sync.WaitGroup
	if err := svc.pools.reconcile(t.Context(), t.Context(), &starts); err != nil {
		t.Fatal(err)
	}
	starts.Wait()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if slices.Contains(rt.removed, claimed.ID) {
		t.Errorf("removed a sandbox its session claimed during the reconcile: %v", rt.removed)
	}
	if !slices.Contains(rt.removed, orphan.ID) {
		t.Errorf("kept a pooled sandbox with no row: %v", rt.removed)
	}
}
