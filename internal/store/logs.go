// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
)

// LogLimit is the maximum number of CDP entries retained per session.
const LogLimit = 50_000

// AppendLogs atomically assigns sequence numbers, counts dropped records and trims the oldest.
// Slices are in gateway submission order for this session.
func (s *Store) AppendLogs(ctx context.Context, id string, entries []json.RawMessage, dropped int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var seq int64
		err := tx.QueryRow(ctx, `UPDATE sessions SET log_sequence=log_sequence+$2::bigint,logs_dropped=logs_dropped+$3::bigint+
		  (greatest(log_sequence+$2::bigint-$4::bigint,0)-greatest(log_sequence-$4::bigint,0))
		  WHERE id=$1 AND log_session RETURNING log_sequence`, id, len(entries), dropped, LogLimit).Scan(&seq)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		first := seq - int64(len(entries)) + 1
		if len(entries) > 0 {
			_, err = tx.CopyFrom(ctx, pgx.Identifier{"cdp_logs"}, []string{"session_id", "seq", "entry"}, pgx.CopyFromSlice(len(entries), func(i int) ([]any, error) {
				return []any{id, first + int64(i), entries[i]}, nil
			}))
			if err != nil {
				return err
			}
		}
		if seq > LogLimit {
			_, err = tx.Exec(ctx, "DELETE FROM cdp_logs WHERE session_id=$1 AND seq<=$2", id, seq-LogLimit)
		}
		return err
	})
}

// Logs returns persisted entries in observation order.
func (s *Store) Logs(ctx context.Context, project, id string) ([]json.RawMessage, error) {
	if _, err := s.Get(ctx, project, id); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, "SELECT entry FROM cdp_logs WHERE session_id=$1 ORDER BY seq", id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
}
