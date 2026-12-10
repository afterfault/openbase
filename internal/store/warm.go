// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Warm is a pre-started sandbox in a pool.
type Warm struct {
	ID, Pool, Spec, RuntimeID, AgentURL, State, SessionID string
	CreatedAt                                             time.Time
	ReadyAt, ClaimedAt                                    *time.Time
}

// AddWarm records a sandbox the pool manager is about to start under the
// settings fingerprinted by spec.
func (s *Store) AddWarm(ctx context.Context, id, pool, spec string) error {
	_, err := s.db.Exec(ctx, "INSERT INTO warm_sandboxes(id,pool,spec) VALUES($1,$2,$3)", id, pool, spec)
	return err
}

// WarmStarted records the runtime instance of a starting sandbox.
func (s *Store) WarmStarted(ctx context.Context, id, runtimeID, agentURL string) error {
	_, err := s.db.Exec(ctx, "UPDATE warm_sandboxes SET runtime_id=$2,agent_url=$3 WHERE id=$1 AND state='starting'", id, runtimeID, agentURL)
	return err
}

// WarmReady makes a started sandbox claimable.
func (s *Store) WarmReady(ctx context.Context, id string) (bool, error) {
	tag, err := s.db.Exec(ctx, "UPDATE warm_sandboxes SET state='ready',ready_at=now() WHERE id=$1 AND state='starting'", id)
	return err == nil && tag.RowsAffected() == 1, err
}

// DeleteWarm forgets a sandbox and reports whether the row still existed.
func (s *Store) DeleteWarm(ctx context.Context, id string) (bool, error) {
	tag, err := s.db.Exec(ctx, "DELETE FROM warm_sandboxes WHERE id=$1", id)
	return err == nil && tag.RowsAffected() == 1, err
}

// RetireWarm removes a ready sandbox from the pool unless a session is
// claiming it right now.
func (s *Store) RetireWarm(ctx context.Context, id string) (bool, error) {
	tag, err := s.db.Exec(ctx, `DELETE FROM warm_sandboxes WHERE id IN (SELECT id FROM warm_sandboxes
		WHERE id=$1 AND state<>'claimed' FOR UPDATE SKIP LOCKED)`, id)
	return err == nil && tag.RowsAffected() == 1, err
}

// ClaimWarm hands the oldest ready sandbox of pool started under spec to a
// session. Each sandbox is claimed at most once.
func (s *Store) ClaimWarm(ctx context.Context, pool, spec, sessionID string) (Warm, error) {
	var w Warm
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `UPDATE warm_sandboxes SET state='claimed',session_id=$2,claimed_at=now() WHERE id = (
			SELECT id FROM warm_sandboxes WHERE pool=$1 AND spec=$3 AND state='ready' ORDER BY ready_at LIMIT 1 FOR UPDATE SKIP LOCKED)
			RETURNING id,pool,spec,runtime_id,agent_url,state,coalesce(session_id,''),created_at,ready_at,claimed_at`, pool, sessionID, spec).
			Scan(&w.ID, &w.Pool, &w.Spec, &w.RuntimeID, &w.AgentURL, &w.State, &w.SessionID, &w.CreatedAt, &w.ReadyAt, &w.ClaimedAt)
		if err != nil {
			return missing(err)
		}
		_, err = tx.Exec(ctx, "INSERT INTO warm_claims(pool) VALUES($1)", pool)
		return err
	})
	return w, err
}

// HasReadyWarm reports whether pool has a ready sandbox started under spec.
func (s *Store) HasReadyWarm(ctx context.Context, pool, spec string) (bool, error) {
	var ok bool
	err := s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM warm_sandboxes WHERE pool=$1 AND spec=$2 AND state='ready')", pool, spec).Scan(&ok)
	return ok, err
}

// Warms lists every pool row.
func (s *Store) Warms(ctx context.Context) ([]Warm, error) {
	rows, err := s.db.Query(ctx, "SELECT id,pool,spec,runtime_id,agent_url,state,coalesce(session_id,''),created_at,ready_at,claimed_at FROM warm_sandboxes ORDER BY created_at")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Warm, error) {
		var w Warm
		err := r.Scan(&w.ID, &w.Pool, &w.Spec, &w.RuntimeID, &w.AgentURL, &w.State, &w.SessionID, &w.CreatedAt, &w.ReadyAt, &w.ClaimedAt)
		return w, err
	})
}

// WarmMiss records a create the pool had no ready sandbox for; WarmClaims
// counts it with the claims, as demand.
func (s *Store) WarmMiss(ctx context.Context, pool string) error {
	_, err := s.db.Exec(ctx, "INSERT INTO warm_claims(pool) VALUES($1)", pool)
	return err
}

// WarmClaims counts a pool's claims and misses in the last window and drops
// older ones.
func (s *Store) WarmClaims(ctx context.Context, pool string, window time.Duration) (int, error) {
	if _, err := s.db.Exec(ctx, "DELETE FROM warm_claims WHERE claimed_at < now()-$1*interval '1 second'", seconds(10*window)); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRow(ctx, "SELECT count(*) FROM warm_claims WHERE pool=$1 AND claimed_at >= now()-$2*interval '1 second'", pool, seconds(window)).Scan(&n)
	return n, err
}
