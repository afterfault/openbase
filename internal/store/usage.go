// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Usage event kinds (migration 126). The ledger is insert-only.
const (
	UsageClaimed       = "session_claimed"
	UsageActive        = "active_heartbeat_1s"
	UsagePaused        = "idle_paused"
	UsageResumed       = "idle_resumed"
	UsageStopped       = "session_stopped"
	UsageProxyUpstream = "proxy_bytes_upstream"
	UsageDietSaved     = "proxy_bytes_saved_by_diet"
)

// UsageEvent is one ledger row.
type UsageEvent struct {
	ID                     int64
	SessionID, ProjectID   string
	Kind                   string
	At                     time.Time
	Quantity               int64
	PeriodStart, PeriodEnd *time.Time
}

// meterActive appends the session's running, unpaused seconds since the last
// metered instant (its running_at, the end of the last heartbeat, or its last
// resume, whichever is latest) up to upTo, or the database's now() when upTo
// is NULL. Between heartbeats the partial second is carried (floor); the
// final call of an interval (pause or stop) rounds it up, so every active
// interval is metered as exactly ceil(its length) seconds. The time comes
// from the database clock only, never a replica's.
const meterActive = `INSERT INTO usage_events(session_id,project_id,kind,quantity,period_start,period_end)
SELECT s.id, s.project_id, 'active_heartbeat_1s', q.n, c.cur, c.cur + q.n * interval '1 second'
FROM sessions s
CROSS JOIN LATERAL (SELECT greatest(s.running_at,
	(SELECT max(period_end) FROM usage_events WHERE session_id=s.id AND kind='active_heartbeat_1s'),
	(SELECT max(at) FROM usage_events WHERE session_id=s.id AND kind='idle_resumed')) AS cur) c
CROSS JOIN LATERAL (SELECT (CASE WHEN $2 THEN ceil(e) ELSE floor(e) END)::bigint AS n
	FROM (SELECT extract(epoch FROM coalesce($3::timestamptz, now()) - c.cur) AS e) x) q
WHERE s.id=$1 AND s.running_at IS NOT NULL AND s.paused_at IS NULL AND q.n > 0
ON CONFLICT DO NOTHING`

// MeterActive records a heartbeat of the session's active seconds while
// owner still owns it and it runs unpaused.
func (s *Store) MeterActive(ctx context.Context, id, owner string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var ok bool
		err := tx.QueryRow(ctx, "SELECT true FROM sessions WHERE id=$1 AND status='RUNNING' AND coalesce(owner,'')=$2 FOR UPDATE", id, owner).Scan(&ok)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, meterActive, id, false, nil)
		return err
	})
}

// Pause marks an owned running session paused, metering its active time up
// to the same instant. It reports false when the session was not running,
// not owned by owner, or already paused.
func (s *Store) Pause(ctx context.Context, id, owner string) (bool, error) {
	var paused bool
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var project string
		err := tx.QueryRow(ctx, "SELECT project_id FROM sessions WHERE id=$1 AND status='RUNNING' AND paused_at IS NULL AND running_at IS NOT NULL AND coalesce(owner,'')=$2 FOR UPDATE", id, owner).Scan(&project)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// now() is the transaction's start, so the last heartbeat ends
		// exactly where the pause begins.
		if _, err := tx.Exec(ctx, meterActive, id, true, nil); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE sessions SET paused_at=now() WHERE id=$1", id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO usage_events(session_id,project_id,kind) VALUES($1,$2,'idle_paused')", id, project)
		paused = err == nil
		return err
	})
	return paused, err
}

// Resume clears an owned session's pause; metering restarts from now. It
// reports false when the session was not paused or is not owner's.
func (s *Store) Resume(ctx context.Context, id, owner string) (bool, error) {
	var resumed bool
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var project string
		err := tx.QueryRow(ctx, "UPDATE sessions SET paused_at=NULL WHERE id=$1 AND paused_at IS NOT NULL AND status='RUNNING' AND coalesce(owner,'')=$2 RETURNING project_id", id, owner).Scan(&project)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO usage_events(session_id,project_id,kind) VALUES($1,$2,'idle_resumed')", id, project)
		resumed = err == nil
		return err
	})
	return resumed, err
}

// meterClaim records the claim of a session that has just become ready.
func meterClaim(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `INSERT INTO usage_events(session_id,project_id,kind,at)
		SELECT id,project_id,'session_claimed',running_at FROM sessions WHERE id=$1 AND running_at IS NOT NULL
		ON CONFLICT DO NOTHING`, id)
	return err
}

// meterStop closes a just-ended session's ledger: the last active seconds up
// to ended_at (unless it ended paused) and the stop. A session that never
// became ready was never claimed and gets neither.
func meterStop(ctx context.Context, tx pgx.Tx, r Session) error {
	if r.RunningAt == nil || r.EndedAt == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, meterActive, r.ID, true, *r.EndedAt); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO usage_events(session_id,project_id,kind,at) VALUES($1,$2,'session_stopped',$3)
		ON CONFLICT DO NOTHING`, r.ID, r.ProjectID, *r.EndedAt)
	return err
}

// UsageEvents lists a session's ledger rows in order.
func (s *Store) UsageEvents(ctx context.Context, session string) ([]UsageEvent, error) {
	rows, err := s.db.Query(ctx, "SELECT id,session_id,project_id,kind,at,quantity,period_start,period_end FROM usage_events WHERE session_id=$1 ORDER BY id", session)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (UsageEvent, error) {
		var e UsageEvent
		err := r.Scan(&e.ID, &e.SessionID, &e.ProjectID, &e.Kind, &e.At, &e.Quantity, &e.PeriodStart, &e.PeriodEnd)
		return e, err
	})
}
