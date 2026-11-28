// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/afterfault/openbase/internal/contract"
)

// ReplayPage is one rendered page of a recorded session: an HLS playlist
// whose segments are blobs, and an optional MP4 download.
type ReplayPage struct {
	SessionID      string
	Index          int
	TargetID, URL  string
	StartMs, EndMs int64
	Playlist       string
	Segments       []string
	MP4Status      string
	MP4Blob        string
	MP4CompletedAt *time.Time
}

// QueueReplay marks an ended recorded session for rendering.
func (s *Store) QueueReplay(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, "UPDATE sessions SET replay_status='pending' WHERE id=$1 AND record_session AND replay_status IS NULL AND NOT purged", id)
	return err
}

// ResetReplays returns renders interrupted by a restart to the queue.
func (s *Store) ResetReplays(ctx context.Context) error {
	_, err := s.db.Exec(ctx, "UPDATE sessions SET replay_status='pending' WHERE replay_status='rendering'")
	return err
}

// ClaimReplay takes the oldest pending render. Workers in other processes
// skip it while this one holds it.
func (s *Store) ClaimReplay(ctx context.Context) (string, error) {
	var id string
	err := s.db.QueryRow(ctx, `UPDATE sessions SET replay_status='rendering' WHERE id=(
		SELECT id FROM sessions WHERE replay_status='pending' AND NOT purged ORDER BY ended_at LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING id`).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// SaveReplay stores the rendered pages, marks the session done and returns the
// frame chunks' blobs, which the caller removes.
func (s *Store) SaveReplay(ctx context.Context, id string, pages []ReplayPage) ([]string, error) {
	var frames []string
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var requested bool
		if err := tx.QueryRow(ctx, "UPDATE sessions SET replay_status='done' WHERE id=$1 RETURNING mp4_requested", id).Scan(&requested); err != nil {
			return missing(err)
		}
		status := "NOT_REQUESTED"
		if requested {
			status = "PENDING"
		}
		for _, p := range pages {
			if _, err := tx.Exec(ctx, `INSERT INTO replay_pages(session_id,idx,target_id,url,start_ms,end_ms,playlist,segments,mp4_status)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT DO NOTHING`, id, p.Index, p.TargetID, p.URL, p.StartMs, p.EndMs, p.Playlist, p.Segments, status); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, "DELETE FROM observe_chunks WHERE session_id=$1 AND kind='frames' RETURNING blob_id", id)
		if err != nil {
			return err
		}
		frames, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return frames, err
}

// FailReplay records that a session's replay could not be rendered.
func (s *Store) FailReplay(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, "UPDATE sessions SET replay_status='failed' WHERE id=$1", id)
	return err
}

const replayCols = "session_id,idx,target_id,url,start_ms,end_ms,playlist,segments,mp4_status,coalesce(mp4_blob,''),mp4_completed_at"

func replayPage(row pgx.CollectableRow) (ReplayPage, error) {
	var p ReplayPage
	err := row.Scan(&p.SessionID, &p.Index, &p.TargetID, &p.URL, &p.StartMs, &p.EndMs, &p.Playlist, &p.Segments, &p.MP4Status, &p.MP4Blob, &p.MP4CompletedAt)
	return p, err
}

// ReplayPages lists a session's rendered pages in order.
func (s *Store) ReplayPages(ctx context.Context, id string) ([]ReplayPage, error) {
	rows, err := s.db.Query(ctx, "SELECT "+replayCols+" FROM replay_pages WHERE session_id=$1 ORDER BY idx", id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, replayPage)
}

// RequestMP4 asks for MP4 downloads of every page, now or once rendered.
// Failed pages are retried.
func (s *Store) RequestMP4(ctx context.Context, id string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "UPDATE sessions SET mp4_requested=true WHERE id=$1", id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE replay_pages SET mp4_status='PENDING' WHERE session_id=$1 AND mp4_status IN ('NOT_REQUESTED','FAILED')", id)
		return err
	})
}

// NextMP4 returns a page waiting for its MP4, if any.
func (s *Store) NextMP4(ctx context.Context) (ReplayPage, bool, error) {
	rows, err := s.db.Query(ctx, "SELECT "+replayCols+" FROM replay_pages WHERE mp4_status='PENDING' LIMIT 1")
	if err != nil {
		return ReplayPage{}, false, err
	}
	p, err := pgx.CollectExactlyOneRow(rows, replayPage)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, false, nil
	}
	return p, err == nil, err
}

// FinishMP4 records an MP4 render; an empty blob marks it failed. A page that
// is gone (its session's project was deleted, or retention removed it) is
// contract.ErrNotFound: nothing records the blob, so the caller removes it.
func (s *Store) FinishMP4(ctx context.Context, id string, idx int, blob string) error {
	var tag pgconn.CommandTag
	var err error
	if blob == "" {
		tag, err = s.db.Exec(ctx, "UPDATE replay_pages SET mp4_status='FAILED' WHERE session_id=$1 AND idx=$2", id, idx)
	} else {
		tag, err = s.db.Exec(ctx, "UPDATE replay_pages SET mp4_status='COMPLETED', mp4_blob=$3, mp4_completed_at=now() WHERE session_id=$1 AND idx=$2", id, idx, blob)
	}
	if err == nil && tag.RowsAffected() == 0 {
		return contract.ErrNotFound
	}
	return err
}
