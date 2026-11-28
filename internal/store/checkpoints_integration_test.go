// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func TestCheckpointsAreProjectScopedAndExpire(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	p1, err := s.CreateProject(ctx, "one", 2)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := s.CreateProject(ctx, "two", 2)
	if err != nil {
		t.Fatal(err)
	}
	live, err := s.AddCheckpoint(ctx, store.Checkpoint{ID: "ckpt_live", ProjectID: p1, SessionID: "s1", SnapshotID: "sn-1", Policy: "pol", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil || live.Policy != "pol" || live.SnapshotID != "sn-1" {
		t.Fatalf("add %+v %v", live, err)
	}
	if _, err := s.AddCheckpoint(ctx, store.Checkpoint{ID: "ckpt_old", ProjectID: p1, SessionID: "s1", SnapshotID: "sn-0", Policy: "pol", ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddFork(ctx, "ckpt_live", "f1"); err != nil {
		t.Fatal(err)
	}
	// Another project's key sees nothing and deletes nothing.
	if _, err := s.GetCheckpoint(ctx, p2, "ckpt_live"); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("cross-project get: %v", err)
	}
	if err := s.DeleteCheckpoint(ctx, p2, "ckpt_live"); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("cross-project delete: %v", err)
	}
	if n, err := s.DeleteExpiredCheckpoints(ctx); err != nil || n != 1 {
		t.Fatalf("expiry removed %d, %v", n, err)
	}
	if _, err := s.GetCheckpoint(ctx, p1, "ckpt_old"); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("expired checkpoint kept: %v", err)
	}
	if err := s.DeleteCheckpoint(ctx, p1, "ckpt_live"); err != nil {
		t.Fatal(err)
	}
	if forks, err := s.Forks(ctx, "ckpt_live"); err != nil || len(forks) != 0 {
		t.Fatalf("forks of a deleted checkpoint: %v %v", forks, err)
	}
	if err := s.DeleteCheckpoint(ctx, p1, "ckpt_live"); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}
