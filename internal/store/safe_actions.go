// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/contract"
)

// ErrActionLimit is returned when a session already has the most safe-action
// records it may store.
var ErrActionLimit = errors.New("the session has its maximum number of safe-action records")

// ErrActionChanged is returned for a report that changes what an action
// asks for (method, URL, headers, body, request digest) or, once set, the
// page details it was shown with. A receipt binds to the stored record, so
// it never changes after it is first stored.
var ErrActionChanged = errors.New("the report changes a held request's fields, which are fixed once stored")

// sameRequest reports whether b asks for what a, the stored record, asked
// for. The page details (element, frame and page URL, and the summary
// built from them) arrive in a later report, so they may be filled in
// once, never changed.
func sameRequest(a, b contract.Action) bool {
	fixed := func(x contract.Action) ([]byte, error) {
		return json.Marshal([]any{x.Method, x.URL, x.Host, x.ResourceType, x.Headers, x.HeadersOmitted, x.Body, x.RequestDigest, sameTxn(x.Transaction), x.CreatedAt.UnixMilli()})
	}
	fa, err1 := fixed(a)
	fb, err2 := fixed(b)
	if err1 != nil || err2 != nil || string(fa) != string(fb) {
		return false
	}
	if a.Element == "" && a.FrameURL == "" && a.PageURL == "" {
		return true
	}
	return a.Element == b.Element && a.FrameURL == b.FrameURL && a.PageURL == b.PageURL && a.Summary == b.Summary
}

// sameTxn is a transaction as sameRequest compares it: an x402
// requirement is JSON the record column (jsonb) stores with its own key
// order and spacing, so it is compared re-encoded with sorted keys and its
// numbers as written.
func sameTxn(t *contract.ActionTransaction) any {
	if t == nil || t.X402 == nil {
		return t
	}
	c, p := *t, *t.X402
	d := json.NewDecoder(bytes.NewReader(p.Requirement))
	d.UseNumber()
	var v any
	if d.Decode(&v) == nil {
		if b, err := json.Marshal(v); err == nil {
			p.Requirement = b
		}
	}
	c.X402 = &p
	return c
}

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
		var stored contract.Action
		err := tx.QueryRow(ctx, "SELECT status, record FROM safe_actions WHERE session_id=$1 AND id=$2", session, a.ID).Scan(&before, &stored)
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
		if !sameRequest(stored, a) {
			// A decided record changes no more anyway, so a late report of
			// it is ignored, as below; a pending one is refused.
			after = before
			if before != contract.ActionPending {
				return nil
			}
			return ErrActionChanged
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
		// A completion, once reported, stays (the control plane's own copy
		// of a decision may land after the agent's report of the response).
		_, err = tx.Exec(ctx, `UPDATE safe_actions SET status=$3,
			record=CASE WHEN record ? 'completion' AND NOT $4::jsonb ? 'completion' THEN $4::jsonb || jsonb_build_object('completion', record->'completion') ELSE $4::jsonb END,
			screenshot=coalesce($5,screenshot), updated_at=greatest(updated_at,$6)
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

// ClosedAction is a hold a session's end closed: the session's project and
// the record as stored.
type ClosedAction struct {
	Project string
	Action  contract.Action
}

// Who and why for holds closed by a session's end.
const (
	SessionEndDecider = "session_end"
	sessionEndReason  = "the session ended before a decision"
)

// CloseEndedSafeActions decides the holds still pending in sessions that
// ended more than grace ago, at most limit sessions per call: rejected, or
// gone when the session's onTimeout is approve (an ended session cannot send
// the request). It runs under the same per-session lock as PutSafeAction, so
// each record leaves pending once, here or by a report, and returns the
// records it moved for the decided webhook. The grace lets the agent's own
// last reports land first.
func (s *Store) CloseEndedSafeActions(ctx context.Context, grace time.Duration, limit int) ([]ClosedAction, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT a.session_id, s.project_id, coalesce(s.observe_options->'safeActions'->>'onTimeout','')
		FROM safe_actions a JOIN sessions s ON s.id=a.session_id
		WHERE a.status='pending' AND s.ended_at IS NOT NULL AND s.ended_at < now()-make_interval(secs => $1)
		LIMIT $2`, grace.Seconds(), limit)
	if err != nil {
		return nil, err
	}
	type ended struct{ session, project, onTimeout string }
	var sessions []ended
	for rows.Next() {
		var e ended
		if err := rows.Scan(&e.session, &e.project, &e.onTimeout); err != nil {
			rows.Close()
			return nil, err
		}
		sessions = append(sessions, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []ClosedAction
	for _, e := range sessions {
		status := contract.ActionRejected
		if e.onTimeout == "approve" {
			status = contract.ActionGone
		}
		err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('safe-actions'), hashtext($1))", e.session); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, "SELECT record FROM safe_actions WHERE session_id=$1 AND status='pending' ORDER BY seq FOR UPDATE", e.session)
			if err != nil {
				return err
			}
			var list []contract.Action
			for rows.Next() {
				var raw []byte
				var a contract.Action
				if err := rows.Scan(&raw); err != nil {
					rows.Close()
					return err
				}
				if err := json.Unmarshal(raw, &a); err != nil {
					rows.Close()
					return err
				}
				list = append(list, a)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			now := time.Now().UTC()
			for _, a := range list {
				a.SessionID = e.session
				a.Status, a.Outcome, a.DecidedBy, a.Reason = status, "gone", SessionEndDecider, sessionEndReason
				a.DecidedAt, a.UpdatedAt = &now, now
				rec, err := json.Marshal(a)
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, "UPDATE safe_actions SET status=$3, record=$4, updated_at=$5 WHERE session_id=$1 AND id=$2", e.session, a.ID, status, rec, now); err != nil {
					return err
				}
				out = append(out, ClosedAction{Project: e.project, Action: a})
			}
			return nil
		})
		if err != nil {
			return out, err
		}
	}
	return out, nil
}
