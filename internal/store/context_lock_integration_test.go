// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

// A session saves its context after it is marked ended. The stale-lock sweep
// must not take the lock away during that save, or the save fails with "not
// found" and the profile is lost; a lock left by a session that ended long
// ago (a control plane that died mid-save) is still released.
func TestUnlockStaleSparesASaveInProgress(t *testing.T) {
	s, dsn := storetest.Postgres(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, _ := auth.NewAPIKey()
	if err := s.Bootstrap(ctx, auth.Digest(key), 4); err != nil {
		t.Fatal(err)
	}
	p, err := s.Authenticate(ctx, auth.Digest(key))
	if err != nil {
		t.Fatal(err)
	}
	cx, err := s.CreateContext(ctx, p.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	sess, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2", ContextID: cx.ID, ContextPersist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finish(ctx, sess.ID, "COMPLETED", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.UnlockStale(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveContext(ctx, cx.ID, sess.ID, "blob-1"); err != nil {
		t.Fatalf("save right after the session ended: %v (the sweep released the lock mid-save)", err)
	}

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "UPDATE sessions SET ended_at=now()-interval '1 hour' WHERE id=$1", sess.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.UnlockStale(ctx); err != nil {
		t.Fatal(err)
	}
	var holder string
	if err := conn.QueryRow(ctx, "SELECT coalesce(locked_by,'') FROM contexts WHERE id=$1", cx.ID).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	if holder != "" {
		t.Fatalf("a lock held by a session that ended an hour ago was kept: %q", holder)
	}
}
