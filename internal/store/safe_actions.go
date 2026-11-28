// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/contract"
)

// ErrActionLimit is returned when a session already has the most safe-action
// records it may store.
var ErrActionLimit = errors.New("the session has its maximum number of safe-action records")

// PutSafeAction stores one safe-action record an agent reported, keeping at
// most limit records per session. Records only move forward: a pending
// report for an action already decided keeps the decision (reports can be
// retried and arrive late), and a screenshot, once stored, is kept. It
// returns the status stored before ("" for a new record) and after.
func (s *Store) PutSafeAction(ctx context.Context, session string, a contract.Action, shot []byte, limit int) (before, after string, err error) {
	rec, err := json.Marshal(a)
	if err != nil {
		return "", "", err
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('safe-actions'), hashtext($1))", session); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, "SELECT status FROM safe_actions WHERE session_id=$1 AND id=$2", session, a.ID).Scan(&before)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			var n int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM safe_actions WHERE session_id=$1", session).Scan(&n); err != nil {
				return err
			}
			if n >= limit {
				return ErrActionLimit
			}
			after = a.Status
			_, err = tx.Exec(ctx, `INSERT INTO safe_actions(session_id,id,status,record,screenshot,created_at,updated_at)
				VALUES($1,$2,$3,$4,$5,$6,$7)`, session, a.ID, a.Status, rec, nullBytes(shot), a.CreatedAt, a.UpdatedAt)
			return err
		case err != nil:
			return err
		}
		after = a.Status
		if before != contract.ActionPending && a.Status == contract.ActionPending {
			// A late detail report for a decided action: keep the decision
			// and take only the screenshot.
			after = before
			_, err = tx.Exec(ctx, "UPDATE safe_actions SET screenshot=coalesce(screenshot,$3) WHERE session_id=$1 AND id=$2", session, a.ID, nullBytes(shot))
			return err
		}
		if before != contract.ActionPending && a.Status != before {
			// Decisions are final; a different one is a stale or bad report.
			after = before
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE safe_actions SET status=$3, record=$4, screenshot=coalesce($5,screenshot), updated_at=greatest(updated_at,$6)
			WHERE session_id=$1 AND id=$2`, session, a.ID, a.Status, rec, nullBytes(shot), a.UpdatedAt)
		return err
	})
	return before, after, err
}

func nullBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

// SafeActions returns a session's records in the order they were first
// reported, only those with status when it is not "".
func (s *Store) SafeActions(ctx context.Context, session, status string) ([]contract.Action, error) {
	rows, err := s.db.Query(ctx, "SELECT record FROM safe_actions WHERE session_id=$1 AND ($2='' OR status=$2) ORDER BY seq", session, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.Action{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var a contract.Action
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SafeAction returns one record and whether it has a screenshot.
func (s *Store) SafeAction(ctx context.Context, session, id string) (contract.Action, error) {
	var raw []byte
	var a contract.Action
	if err := s.db.QueryRow(ctx, "SELECT record FROM safe_actions WHERE session_id=$1 AND id=$2", session, id).Scan(&raw); err != nil {
		return a, missing(err)
	}
	err := json.Unmarshal(raw, &a)
	return a, err
}

// SafeActionScreenshot returns the JPEG taken when an action was held.
func (s *Store) SafeActionScreenshot(ctx context.Context, session, id string) ([]byte, error) {
	var b []byte
	err := s.db.QueryRow(ctx, "SELECT screenshot FROM safe_actions WHERE session_id=$1 AND id=$2 AND screenshot IS NOT NULL", session, id).Scan(&b)
	return b, missing(err)
}
