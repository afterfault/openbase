// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// Checkpoint is an experimental memory snapshot of a session's sandbox.
type Checkpoint struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"projectId"`
	SessionID string    `json:"sessionId"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
	// SnapshotID is the runtime's memory snapshot (on Firecracker, with the
	// replica that holds its files after a ':'); Policy digests the runtime
	// settings it was taken under (runtime.Checkpointer.Policy).
	SnapshotID string `json:"-"`
	Policy     string `json:"-"`
}

const checkpointCols = "id,project_id,session_id,created_at,expires_at,snapshot_id,policy"

// AddCheckpoint records a checkpoint.
func (s *Store) AddCheckpoint(ctx context.Context, c Checkpoint) (Checkpoint, error) {
	row := s.db.QueryRow(ctx, `INSERT INTO x_checkpoints (id,project_id,session_id,snapshot_id,policy,expires_at)
		VALUES ($1,$2,$3,$4,$5,$6) RETURNING `+checkpointCols, c.ID, c.ProjectID, c.SessionID, c.SnapshotID, c.Policy, c.ExpiresAt)
	return checkpoint(row.Scan)
}

// GetCheckpoint returns a project's checkpoint.
func (s *Store) GetCheckpoint(ctx context.Context, project, id string) (Checkpoint, error) {
	return checkpoint(s.db.QueryRow(ctx, "SELECT "+checkpointCols+" FROM x_checkpoints WHERE project_id=$1 AND id=$2", project, id).Scan)
}

// DeleteCheckpoint removes a project's checkpoint and its fork records.
func (s *Store) DeleteCheckpoint(ctx context.Context, project, id string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM x_checkpoints WHERE project_id=$1 AND id=$2", project, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return contract.ErrNotFound
	}
	return nil
}

// DeleteExpiredCheckpoints removes checkpoints whose memory snapshot is past
// its retention, and returns how many.
func (s *Store) DeleteExpiredCheckpoints(ctx context.Context) (int64, error) {
	tag, err := s.db.Exec(ctx, "DELETE FROM x_checkpoints WHERE expires_at <= now()")
	return tag.RowsAffected(), err
}

// AddFork records that session was started from checkpoint.
func (s *Store) AddFork(ctx context.Context, checkpoint, session string) error {
	_, err := s.db.Exec(ctx, "INSERT INTO x_checkpoint_forks (session_id,checkpoint_id) VALUES ($1,$2)", session, checkpoint)
	return err
}

// Forks lists the sessions started from a checkpoint, oldest first.
func (s *Store) Forks(ctx context.Context, checkpoint string) ([]string, error) {
	rows, err := s.db.Query(ctx, "SELECT session_id FROM x_checkpoint_forks WHERE checkpoint_id=$1 ORDER BY created_at,session_id", checkpoint)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func checkpoint(scan func(...any) error) (Checkpoint, error) {
	var c Checkpoint
	err := scan(&c.ID, &c.ProjectID, &c.SessionID, &c.CreatedAt, &c.ExpiresAt, &c.SnapshotID, &c.Policy)
	return c, missing(err)
}
