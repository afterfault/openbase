// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/jackc/pgx/v5"
)

// NavigationPolicy returns a project's navigation policy, or nil when it has none.
func (s *Store) NavigationPolicy(ctx context.Context, project string) (*contract.NavigationRules, error) {
	var raw []byte
	err := s.db.QueryRow(ctx, "SELECT policy FROM navigation_policies WHERE project_id=$1", project).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r contract.NavigationRules
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// SetNavigationPolicy stores a project's validated navigation policy,
// replacing any earlier one. It returns the creation and update times.
func (s *Store) SetNavigationPolicy(ctx context.Context, project string, r contract.NavigationRules) (created, updated time.Time, err error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return created, updated, err
	}
	err = s.db.QueryRow(ctx, `INSERT INTO navigation_policies(project_id,policy) VALUES($1,$2)
		ON CONFLICT (project_id) DO UPDATE SET policy=EXCLUDED.policy, updated_at=now()
		RETURNING created_at,updated_at`, project, raw).Scan(&created, &updated)
	return created, updated, err
}

// DeleteNavigationPolicy removes a project's navigation policy. It returns
// contract.ErrNotFound when there was none.
func (s *Store) DeleteNavigationPolicy(ctx context.Context, project string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM navigation_policies WHERE project_id=$1", project)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return contract.ErrNotFound
	}
	return nil
}

// AddNavigationViolations stores refused destinations for a session, keeping
// at most limit rows per session; the rest, and dropped, only add to the
// session's dropped count. It returns how many rows it stored.
func (s *Store) AddNavigationViolations(ctx context.Context, session string, v []contract.NavigationViolation, dropped int64, limit int) (int, error) {
	at := make([]time.Time, len(v))
	kinds, sources, targets, rules := make([]string, len(v)), make([]string, len(v)), make([]string, len(v)), make([]string, len(v))
	for i, x := range v {
		at[i], kinds[i], sources[i], targets[i], rules[i] = x.At, x.Kind, x.Source, x.Target, x.Rule
	}
	var stored int
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Serialises batches of one session so the limit holds.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('navigation-violations'), hashtext($1))", session); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `WITH ins AS (
				INSERT INTO navigation_violations(session_id,occurred_at,kind,source,target,rule)
				SELECT $1,u.at,u.kind,u.source,u.target,u.rule
				FROM unnest($2::timestamptz[],$3::text[],$4::text[],$5::text[],$6::text[]) WITH ORDINALITY AS u(at,kind,source,target,rule,n)
				WHERE u.n <= $7 - (SELECT count(*) FROM navigation_violations WHERE session_id=$1)
				ORDER BY u.n
				RETURNING 1)
			SELECT count(*) FROM ins`, session, at, kinds, sources, targets, rules, limit).Scan(&stored)
		if err != nil {
			return err
		}
		if extra := dropped + int64(len(v)-stored); extra > 0 {
			_, err = tx.Exec(ctx, `INSERT INTO navigation_violation_drops(session_id,dropped) VALUES($1,$2)
				ON CONFLICT (session_id) DO UPDATE SET dropped=navigation_violation_drops.dropped+EXCLUDED.dropped`, session, extra)
		}
		return err
	})
	return stored, err
}

// NavigationViolations returns a session's stored violations in the order
// they were received and the number not stored.
func (s *Store) NavigationViolations(ctx context.Context, session string) ([]contract.NavigationViolation, int64, error) {
	rows, err := s.db.Query(ctx, "SELECT occurred_at,kind,source,target,rule FROM navigation_violations WHERE session_id=$1 ORDER BY seq", session)
	if err != nil {
		return nil, 0, err
	}
	out := []contract.NavigationViolation{}
	for rows.Next() {
		var v contract.NavigationViolation
		if err := rows.Scan(&v.At, &v.Kind, &v.Source, &v.Target, &v.Rule); err != nil {
			rows.Close()
			return nil, 0, err
		}
		v.At = v.At.UTC()
		out = append(out, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	var dropped int64
	err = s.db.QueryRow(ctx, "SELECT coalesce((SELECT dropped FROM navigation_violation_drops WHERE session_id=$1),0)", session).Scan(&dropped)
	return out, dropped, err
}
