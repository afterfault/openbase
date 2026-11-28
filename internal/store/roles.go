// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Role is the database role this store connects as.
func (s *Store) Role(ctx context.Context) (string, error) {
	var role string
	err := s.db.QueryRow(ctx, "SELECT current_user").Scan(&role)
	return role, err
}

// GrantApp gives role, the control plane's own role, what it needs on this
// store's schema: read and write every table except the usage ledger, where
// it may only read and insert. Run it as the schema's owner after Migrate.
// role must be a different, non-superuser role, or none of it holds: a
// table's owner can drop the ledger's triggers and grant itself back any
// privilege, and a superuser skips privileges entirely.
func (s *Store) GrantApp(ctx context.Context, role string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var schema string
		var owner, super bool
		err := tx.QueryRow(ctx, `SELECT current_schema(), pg_has_role($1, c.relowner, 'USAGE'), r.rolsuper
			FROM pg_class c, pg_roles r WHERE c.oid = 'usage_events'::regclass AND r.rolname = $1`, role).Scan(&schema, &owner, &super)
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("the application's database role does not exist")
		}
		if err != nil {
			return err
		}
		if owner || super {
			return errors.New("the application's database role owns the schema or is a superuser; give OPENBASE_DATABASE_URL a separate role")
		}
		r, sc := pgx.Identifier{role}.Sanitize(), pgx.Identifier{schema}.Sanitize()
		for _, q := range []string{
			"GRANT USAGE ON SCHEMA " + sc + " TO " + r,
			"GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA " + sc + " TO " + r,
			"GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA " + sc + " TO " + r,
			"REVOKE UPDATE, DELETE, TRUNCATE, TRIGGER, REFERENCES ON usage_events FROM " + r,
		} {
			if _, err := tx.Exec(ctx, q); err != nil {
				return err
			}
		}
		return nil
	})
}

// LedgerSealed reports whether this store's role is held to the usage
// ledger's append-only rule by privileges: it can neither change rows nor
// remove the triggers that refuse it. False when the control plane runs as
// the schema's owner (the default single-role setup), where the triggers
// stop mistakes but not a deliberate statement.
func (s *Store) LedgerSealed(ctx context.Context) (bool, error) {
	var open bool
	err := s.db.QueryRow(ctx, `SELECT r.rolsuper OR pg_has_role(current_user, c.relowner, 'USAGE')
		OR has_table_privilege('usage_events', 'UPDATE') OR has_table_privilege('usage_events', 'DELETE')
		OR has_table_privilege('usage_events', 'TRUNCATE')
		FROM pg_class c, pg_roles r WHERE c.oid = 'usage_events'::regclass AND r.rolname = current_user`).Scan(&open)
	return !open, err
}
