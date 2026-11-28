// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"errors"
	"time"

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

// A persisting session holds its context's writer lease only while its
// replica renews it: once the lease lapses (a replica that died and was not
// adopted), another session may take the context, and the old holder can no
// longer checkpoint cookies or save over it.
func TestContextWriterLease(t *testing.T) {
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
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	persist := store.CreateParams{ProjectID: p.ID, Region: "us-west-2", ContextID: cx.ID, ContextPersist: true}
	a, _, err := s.Admit(ctx, persist)
	if err != nil {
		t.Fatal(err)
	}
	exec("UPDATE sessions SET status='RUNNING', owner='replica-a' WHERE id=$1", a.ID)
	if _, _, err := s.Admit(ctx, persist); !errors.Is(err, store.ErrContextInUse) {
		t.Fatalf("second writer while the lease is held: %v", err)
	}
	if _, err := s.SaveCookies(ctx, cx.ID, a.ID, "jar-1"); err != nil {
		t.Fatalf("holder checkpoint: %v", err)
	}
	// The replica renews it.
	exec("UPDATE contexts SET lease_expires_at=now()+interval '1 second' WHERE id=$1", cx.ID)
	if err := s.RenewContextLeases(ctx, "replica-a", time.Minute); err != nil {
		t.Fatal(err)
	}
	var left float64
	if err := conn.QueryRow(ctx, "SELECT extract(epoch FROM lease_expires_at-now()) FROM contexts WHERE id=$1", cx.ID).Scan(&left); err != nil || left < 50 {
		t.Fatalf("lease not renewed: %v s, %v", left, err)
	}
	// Another replica's renewal does not touch it; then it lapses.
	exec("UPDATE contexts SET lease_expires_at=now()-interval '1 second' WHERE id=$1", cx.ID)
	if err := s.RenewContextLeases(ctx, "replica-b", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveCookies(ctx, cx.ID, a.ID, "jar-2"); err == nil {
		t.Fatal("checkpoint accepted after the lease lapsed")
	}
	b, _, err := s.Admit(ctx, persist)
	if err != nil {
		t.Fatalf("new writer after the lease lapsed: %v", err)
	}
	if _, err := s.SaveContext(ctx, cx.ID, a.ID, "profile-a"); err == nil {
		t.Fatal("the old holder saved over the new writer")
	}
	if _, err := s.SaveContext(ctx, cx.ID, b.ID, "profile-b"); err != nil {
		t.Fatalf("new writer save: %v", err)
	}
	if j, err := s.ContextJournal(ctx, cx.ID); err != nil || j != "" {
		t.Fatalf("a clean save keeps the older cookie checkpoint: %q %v", j, err)
	}
}
