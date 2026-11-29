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

// Stealth defaults a project can choose (stealth_settings.default_mode).
const (
	// StealthPersonal runs personal sessions in stealth (the default).
	StealthPersonal = "personal"
	// StealthOn runs every session in stealth unless it opts out.
	StealthOn = "on"
	// StealthOff runs no session in stealth unless it opts in.
	StealthOff = "off"
)

// StealthOptions is a session's resolved stealth setting
// (ObserveOptions.Stealth); nil runs an automation browser.
type StealthOptions struct {
	// Locale and Timezone are what the session reports when its proxy's
	// exit is unknown: the personal context's, empty for none.
	Locale   string `json:"locale,omitempty"`
	Timezone string `json:"timezone,omitempty"`
}

// StealthSettings is a project's stealth default and default proxies.
type StealthSettings struct {
	DefaultMode string `json:"defaultMode"`
	// Proxies are the project's default upstream proxies for sessions that
	// pass none, sealed (they hold credentials); nil for none.
	Proxies   []byte    `json:"-"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// StealthSettings returns a project's stealth settings, or the defaults
// (personal sessions only, no proxies) when it has none.
func (s *Store) StealthSettings(ctx context.Context, project string) (StealthSettings, error) {
	v := StealthSettings{DefaultMode: StealthPersonal}
	err := s.db.QueryRow(ctx, "SELECT default_mode,proxies,created_at,updated_at FROM stealth_settings WHERE project_id=$1", project).
		Scan(&v.DefaultMode, &v.Proxies, &v.CreatedAt, &v.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, nil
	}
	return v, err
}

// SetStealthSettings stores a project's validated stealth settings.
func (s *Store) SetStealthSettings(ctx context.Context, project string, v StealthSettings) (StealthSettings, error) {
	err := s.db.QueryRow(ctx, `INSERT INTO stealth_settings(project_id,default_mode,proxies) VALUES($1,$2,$3)
		ON CONFLICT (project_id) DO UPDATE SET default_mode=EXCLUDED.default_mode, proxies=EXCLUDED.proxies, updated_at=now()
		RETURNING created_at,updated_at`, project, v.DefaultMode, v.Proxies).Scan(&v.CreatedAt, &v.UpdatedAt)
	return v, err
}

// DeleteStealthSettings returns a project to the stealth defaults.
func (s *Store) DeleteStealthSettings(ctx context.Context, project string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM stealth_settings WHERE project_id=$1", project)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return contract.ErrNotFound
	}
	return nil
}
