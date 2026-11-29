// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/contract"
)

// MaxSessionLifetime caps how far extending can push a session's end,
// counted from its creation.
const MaxSessionLifetime = 24 * time.Hour

// ExtendSession keeps a live session for at least sec more seconds and
// returns its new end. With activity set, sec also becomes the session's
// idle window, so later calls extend it by the same amount. A session never
// runs past MaxSessionLifetime after its creation.
func (s *Store) ExtendSession(ctx context.Context, project, id string, sec int, activity bool) (time.Time, error) {
	var end time.Time
	err := s.db.QueryRow(ctx, `UPDATE sessions SET
		expires_at=least(greatest(expires_at, now()+$3::integer*interval '1 second'), created_at+$5::integer*interval '1 second'),
		activity_timeout_sec=CASE WHEN $4 THEN $3::integer ELSE activity_timeout_sec END
		WHERE project_id=$1 AND id=$2 AND status IN ('PENDING','RUNNING') RETURNING expires_at`,
		project, id, sec, activity, int(MaxSessionLifetime/time.Second)).Scan(&end)
	if errors.Is(err, pgx.ErrNoRows) {
		return end, contract.ErrNotRunning
	}
	return end, err
}
