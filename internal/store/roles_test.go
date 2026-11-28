// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
	"github.com/jackc/pgx/v5"
)

// With a separate application role, the usage ledger is append-only by
// privilege: the control plane's role can insert and read it, but cannot
// change or delete rows, truncate it, disable or drop its triggers, or grant
// itself those rights back. Everything else it can still write.
func TestLedgerAppendOnlyForAppRole(t *testing.T) {
	owner, dsn := storetest.Postgres(t)
	ctx := t.Context()
	if sealed, err := owner.LedgerSealed(ctx); err != nil || sealed {
		t.Fatalf("the owner reported sealed: %v %v", sealed, err)
	}
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	if _, err = admin.Exec(ctx, "CREATE ROLE openbase_app LOGIN"); err != nil {
		t.Fatal(err)
	}
	if err = owner.GrantApp(ctx, "postgres"); err == nil {
		t.Fatal("granted to the owner itself")
	}
	if err = owner.GrantApp(ctx, "openbase_app"); err != nil {
		t.Fatal(err)
	}
	appDSN := strings.Replace(dsn, "postgres://postgres@", "postgres://openbase_app@", 1)
	app, err := store.Open(ctx, appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if sealed, err := app.LedgerSealed(ctx); err != nil || !sealed {
		t.Fatalf("app role not sealed: %v %v", sealed, err)
	}
	key, _ := auth.NewAPIKey()
	if err = app.Bootstrap(ctx, auth.Digest(key), 5); err != nil {
		t.Fatalf("app role cannot write the other tables: %v", err)
	}
	conn, err := pgx.Connect(ctx, appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err = conn.Exec(ctx, "INSERT INTO usage_events(session_id,project_id,kind) VALUES('s','p','session_claimed')"); err != nil {
		t.Fatalf("app role cannot append: %v", err)
	}
	for _, q := range []string{
		"UPDATE usage_events SET quantity = 0",
		"DELETE FROM usage_events",
		"TRUNCATE usage_events",
		"ALTER TABLE usage_events DISABLE TRIGGER ALL",
		"DROP TRIGGER usage_events_no_change ON usage_events",
		"ALTER TABLE usage_events OWNER TO openbase_app",
		"SET session_replication_role = replica",
	} {
		if _, err := conn.Exec(ctx, q); err == nil {
			t.Errorf("app role ran %q", q)
		}
	}
	// A grant to itself is a no-op (a warning, not an error): still sealed.
	_, _ = conn.Exec(ctx, "GRANT UPDATE, DELETE ON usage_events TO openbase_app")
	if _, err = conn.Exec(ctx, "UPDATE usage_events SET quantity = 0"); err == nil {
		t.Error("app role granted itself UPDATE")
	}
	var n int
	if err = conn.QueryRow(ctx, "SELECT count(*) FROM usage_events").Scan(&n); err != nil || n != 1 {
		t.Fatalf("ledger rows %d %v", n, err)
	}
}
