// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrKeysChanged means a project's keys changed while a caller was changing
// them; it reads them again and retries.
var ErrKeysChanged = errors.New("the project's encryption keys changed concurrently")

// KeyProvider is a project's key-encryption key setting. SealedToken is the
// Vault token sealed with a key derived from OPENBASE_SECRET_KEY.
type KeyProvider struct {
	ProjectID, Provider, KEKID         string
	Address, Mount, KeyName, Namespace string
	SealedToken                        []byte
	UpdatedAt                          time.Time
}

// ProjectKey is one version of a project's data key, wrapped by KEKID.
type ProjectKey struct {
	ProjectID string
	Version   int
	Wrapped   []byte
	KEKID     string
	CreatedAt time.Time
}

const keyProviderCols = "project_id,provider,kek_id,address,mount,key_name,namespace,sealed_token,updated_at"

// KeyProvider returns a project's key setting, or nil when it has none yet
// (its keys, if any, are local).
func (s *Store) KeyProvider(ctx context.Context, project string) (*KeyProvider, error) {
	var p KeyProvider
	err := s.db.QueryRow(ctx, "SELECT "+keyProviderCols+" FROM project_key_providers WHERE project_id=$1", project).
		Scan(&p.ProjectID, &p.Provider, &p.KEKID, &p.Address, &p.Mount, &p.KeyName, &p.Namespace, &p.SealedToken, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func projectKey(row pgx.Row) (ProjectKey, error) {
	var k ProjectKey
	err := row.Scan(&k.ProjectID, &k.Version, &k.Wrapped, &k.KEKID, &k.CreatedAt)
	return k, err
}

// ProjectKey returns one version of a project's data key; contract.ErrNotFound
// when it does not exist, as after the project's keys were destroyed.
func (s *Store) ProjectKey(ctx context.Context, project string, version int) (ProjectKey, error) {
	k, err := projectKey(s.db.QueryRow(ctx, "SELECT project_id,version,wrapped,kek_id,created_at FROM project_keys WHERE project_id=$1 AND version=$2", project, version))
	return k, missing(err)
}

// ProjectKeys returns a project's data key versions, oldest first.
func (s *Store) ProjectKeys(ctx context.Context, project string) ([]ProjectKey, error) {
	rows, err := s.db.Query(ctx, "SELECT project_id,version,wrapped,kek_id,created_at FROM project_keys WHERE project_id=$1 ORDER BY version", project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ProjectKey, error) { return projectKey(r) })
}

// AddProjectKey stores a new data key version. A project with no key setting
// gets initial first. It is ErrKeysChanged when the version exists already or
// the project's key-encryption key is no longer the one k was wrapped by.
func (s *Store) AddProjectKey(ctx context.Context, k ProjectKey, initial KeyProvider) (ProjectKey, error) {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, e := tx.Exec(ctx, "INSERT INTO project_key_providers(project_id,provider,kek_id) VALUES($1,$2,$3) ON CONFLICT (project_id) DO NOTHING",
			k.ProjectID, initial.Provider, initial.KEKID); e != nil {
			return e
		}
		var kek string
		if e := tx.QueryRow(ctx, "SELECT kek_id FROM project_key_providers WHERE project_id=$1 FOR UPDATE", k.ProjectID).Scan(&kek); e != nil {
			return e
		}
		if kek != k.KEKID {
			return ErrKeysChanged
		}
		var e error
		k, e = projectKey(tx.QueryRow(ctx, "INSERT INTO project_keys(project_id,version,wrapped,kek_id) VALUES($1,$2,$3,$4) RETURNING project_id,version,wrapped,kek_id,created_at",
			k.ProjectID, k.Version, k.Wrapped, k.KEKID))
		return e
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return k, ErrKeysChanged
	}
	return k, err
}

// SwitchKeyProvider makes p the project's key setting, replacing every data
// key version with its rewrapped form under p. It is ErrKeysChanged when the
// project's versions are no longer exactly those rewrapped.
func (s *Store) SwitchKeyProvider(ctx context.Context, p KeyProvider, rewrapped []ProjectKey) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, e := tx.Exec(ctx, "SELECT FROM projects WHERE id=$1 FOR UPDATE", p.ProjectID); e != nil {
			return e
		}
		rows, e := tx.Query(ctx, "SELECT version FROM project_keys WHERE project_id=$1 ORDER BY version FOR UPDATE", p.ProjectID)
		if e != nil {
			return e
		}
		have, e := pgx.CollectRows(rows, pgx.RowTo[int])
		if e != nil {
			return e
		}
		want := make([]int, 0, len(rewrapped))
		for _, k := range rewrapped {
			want = append(want, k.Version)
		}
		slices.Sort(want)
		if !slices.Equal(have, want) {
			return ErrKeysChanged
		}
		for _, k := range rewrapped {
			if _, e := tx.Exec(ctx, "UPDATE project_keys SET wrapped=$3,kek_id=$4 WHERE project_id=$1 AND version=$2", p.ProjectID, k.Version, k.Wrapped, p.KEKID); e != nil {
				return e
			}
		}
		_, e = tx.Exec(ctx, `INSERT INTO project_key_providers(project_id,provider,kek_id,address,mount,key_name,namespace,sealed_token) VALUES($1,$2,$3,$4,$5,$6,$7,$8)
			ON CONFLICT (project_id) DO UPDATE SET provider=EXCLUDED.provider,kek_id=EXCLUDED.kek_id,address=EXCLUDED.address,mount=EXCLUDED.mount,
			key_name=EXCLUDED.key_name,namespace=EXCLUDED.namespace,sealed_token=EXCLUDED.sealed_token,updated_at=now()`,
			p.ProjectID, p.Provider, p.KEKID, p.Address, p.Mount, p.KeyName, p.Namespace, p.SealedToken)
		return e
	})
}
