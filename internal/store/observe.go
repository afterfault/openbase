// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"time"
)

// AddObserveChunk records an uploaded chunk unless it would take the session
// past limit bytes, and keeps the agent's drop counter. It reports whether the
// chunk was accepted.
func (s *Store) AddObserveChunk(ctx context.Context, session, kind, blob string, size, dropped, limit int64) (bool, error) {
	tag, err := s.db.Exec(ctx, `WITH s AS (
			UPDATE sessions SET observe_bytes=observe_bytes+$4, observe_dropped=greatest(observe_dropped,$5)
			WHERE id=$1 AND observe_bytes+$4 <= $6 RETURNING id)
		INSERT INTO observe_chunks(session_id,kind,blob_id,size) SELECT id,$2,$3,$4 FROM s`,
		session, kind, blob, size, dropped, limit)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		_, err = s.db.Exec(ctx, "UPDATE sessions SET observe_dropped=greatest(observe_dropped,$2) WHERE id=$1", session, dropped)
	}
	return tag.RowsAffected() == 1, err
}

// ObserveChunks returns a session stream's blob IDs in upload order.
func (s *Store) ObserveChunks(ctx context.Context, session, kind string) ([]string, error) {
	rows, err := s.db.Query(ctx, "SELECT blob_id FROM observe_chunks WHERE session_id=$1 AND kind=$2 ORDER BY seq", session, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ObserveDropped returns how many events the agent dropped for a session.
func (s *Store) ObserveDropped(ctx context.Context, session string) (int64, error) {
	var n int64
	err := s.db.QueryRow(ctx, "SELECT observe_dropped FROM sessions WHERE id=$1", session).Scan(&n)
	return n, missing(err)
}

// Expire deletes recordings, replays, console and network chunks, downloads and CDP
// logs of up to limit sessions that ended before cutoff, and returns the blobs
// to remove. Session records themselves are kept.
func (s *Store) Expire(ctx context.Context, cutoff time.Time, limit int) ([]string, int, error) {
	rows, err := s.db.Query(ctx, `WITH done AS (
			UPDATE sessions SET purged=true WHERE id IN (
				SELECT id FROM sessions WHERE NOT purged AND ended_at < $1 ORDER BY ended_at LIMIT $2)
			RETURNING id),
		chunks AS (DELETE FROM observe_chunks WHERE session_id IN (SELECT id FROM done) RETURNING blob_id),
		files AS (DELETE FROM downloads WHERE session_id IN (SELECT id FROM done) RETURNING blob_id),
		logs AS (DELETE FROM cdp_logs WHERE session_id IN (SELECT id FROM done) RETURNING 1),
		navs AS (DELETE FROM navigation_violations WHERE session_id IN (SELECT id FROM done) RETURNING 1),
		navd AS (DELETE FROM navigation_violation_drops WHERE session_id IN (SELECT id FROM done) RETURNING 1),
		acts AS (DELETE FROM safe_actions WHERE session_id IN (SELECT id FROM done) RETURNING 1),
		evts AS (DELETE FROM session_events WHERE session_id IN (SELECT id FROM done) RETURNING 1),
		owns AS (DELETE FROM tab_owners WHERE session_id IN (SELECT id FROM done) RETURNING 1),
		ownl AS (DELETE FROM tab_owner_log WHERE session_id IN (SELECT id FROM done) RETURNING 1),
		anns AS (DELETE FROM tab_annotations WHERE session_id IN (SELECT id FROM done) RETURNING 1),
		reps AS (DELETE FROM replay_pages WHERE session_id IN (SELECT id FROM done) RETURNING segments, mp4_blob),
		arts AS (DELETE FROM mcp_artifacts a WHERE a.session_id IN (SELECT id FROM done)
			AND NOT EXISTS (SELECT FROM visual_baselines b WHERE b.artifact_id=a.id) RETURNING a.id)
		SELECT blob_id FROM chunks UNION ALL SELECT blob_id FROM files UNION ALL SELECT id FROM arts
		UNION ALL SELECT unnest(segments) FROM reps UNION ALL SELECT mp4_blob FROM reps
		UNION ALL SELECT NULL WHERE (SELECT count(*) FROM logs) + (SELECT count(*) FROM navs) + (SELECT count(*) FROM navd) + (SELECT count(*) FROM acts) + (SELECT count(*) FROM evts) < 0`, cutoff, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var blobs []string
	for rows.Next() {
		var id *string
		if err := rows.Scan(&id); err != nil {
			return nil, 0, err
		}
		if id != nil {
			blobs = append(blobs, *id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	var done int
	err = s.db.QueryRow(ctx, "SELECT count(*) FROM sessions WHERE purged AND ended_at < $1", cutoff).Scan(&done)
	return blobs, done, err
}
