// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/afterfault/openbase/internal/contract"
)

// SafeActionsMinimum returns the project's own minimum hold policy as it was
// saved, nil when it has none. Callers normalize it (safeaction), since a
// policy saved by an older release may no longer validate.
func (s *Store) SafeActionsMinimum(ctx context.Context, project string) (*contract.SafeActionsMinimum, error) {
	var raw []byte
	if err := s.db.QueryRow(ctx, "SELECT safe_actions_minimum FROM projects WHERE id=$1", project).Scan(&raw); err != nil {
		return nil, missing(err)
	}
	if raw == nil {
		return nil, nil
	}
	var m contract.SafeActionsMinimum
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("stored minimum hold policy: %w", err)
	}
	return &m, nil
}

// SetSafeActionsMinimum saves the project's minimum hold policy; nil removes
// it. Sessions created afterwards use it.
func (s *Store) SetSafeActionsMinimum(ctx context.Context, project string, m *contract.SafeActionsMinimum) error {
	var v any // NULL
	if m != nil {
		raw, err := json.Marshal(m)
		if err != nil {
			return err
		}
		v = string(raw)
	}
	tag, err := s.db.Exec(ctx, "UPDATE projects p SET safe_actions_minimum=$2::jsonb,updated_at=now() WHERE p.id=$1 AND "+notDeleting, project, v)
	if err == nil && tag.RowsAffected() == 0 {
		return contract.ErrNotFound
	}
	return err
}
