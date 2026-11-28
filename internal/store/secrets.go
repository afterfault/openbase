// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrBadCursor means a list cursor does not name a record of the listing.
var ErrBadCursor = errors.New("invalid cursor")

// ErrSecretExists means the project already has a secret with that key.
var ErrSecretExists = errors.New("a secret with this key already exists")

// Keypair is a project's HPKE public key; the private half stays sealed.
type Keypair struct {
	ID            string
	PublicKey     []byte
	SealedPrivate []byte
}

// Secret is the public view of a stored secret: its value is never returned.
type Secret struct {
	ID          string    `json:"id"`
	SecretKey   string    `json:"secretKey"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	SealedValue []byte    `json:"-"`
}

// SecretPage selects one page of a cursor listing filtered by creation time.
type SecretPage struct {
	Cursor         string
	Limit          int
	StartAt, EndAt *time.Time
}

const secretCols = "s.id,s.secret_key,s.created_at,s.updated_at,s.sealed_value" //nolint:gosec // column list, not a credential

func scanSecret(row pgx.Row) (Secret, error) {
	var v Secret
	err := row.Scan(&v.ID, &v.SecretKey, &v.CreatedAt, &v.UpdatedAt, &v.SealedValue)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return v, ErrSecretExists
	}
	return v, missing(err)
}

func collectSecrets(rows pgx.Rows, err error) ([]Secret, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Secret{}
	for rows.Next() {
		v, err := scanSecret(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return list, rows.Err()
}

// EnsureKeypair returns the project's keypair, creating it with make on first use.
func (s *Store) EnsureKeypair(ctx context.Context, project string, generate func() (public, sealedPrivate []byte, err error)) (Keypair, error) {
	var k Keypair
	err := s.db.QueryRow(ctx, "SELECT id,public_key,sealed_private FROM secret_keypairs WHERE project_id=$1", project).Scan(&k.ID, &k.PublicKey, &k.SealedPrivate)
	if !errors.Is(err, pgx.ErrNoRows) {
		return k, err
	}
	pub, priv, err := generate()
	if err != nil {
		return k, err
	}
	_, err = s.db.Exec(ctx, "INSERT INTO secret_keypairs(project_id,public_key,sealed_private) VALUES($1,$2,$3) ON CONFLICT (project_id) DO NOTHING", project, pub, priv)
	if err != nil {
		return k, err
	}
	err = s.db.QueryRow(ctx, "SELECT id,public_key,sealed_private FROM secret_keypairs WHERE project_id=$1", project).Scan(&k.ID, &k.PublicKey, &k.SealedPrivate)
	return k, err
}

// KeypairByID returns the project's keypair when id names it.
func (s *Store) KeypairByID(ctx context.Context, project, id string) (Keypair, error) {
	var k Keypair
	err := s.db.QueryRow(ctx, "SELECT id,public_key,sealed_private FROM secret_keypairs WHERE project_id=$1 AND id=$2", project, id).Scan(&k.ID, &k.PublicKey, &k.SealedPrivate)
	return k, missing(err)
}

// CreateSecret stores a sealed value under a new key.
func (s *Store) CreateSecret(ctx context.Context, project, key string, sealed []byte) (Secret, error) {
	return scanSecret(s.db.QueryRow(ctx, "INSERT INTO secrets AS s (project_id,secret_key,sealed_value) VALUES($1,$2,$3) RETURNING "+secretCols, project, key, sealed))
}

// GetSecret returns one secret of the project.
func (s *Store) GetSecret(ctx context.Context, project, id string) (Secret, error) {
	return scanSecret(s.db.QueryRow(ctx, "SELECT "+secretCols+" FROM secrets s WHERE s.project_id=$1 AND s.id=$2", project, id))
}

// UpdateSecret replaces a secret's sealed value.
func (s *Store) UpdateSecret(ctx context.Context, project, id string, sealed []byte) (Secret, error) {
	return scanSecret(s.db.QueryRow(ctx, "UPDATE secrets s SET sealed_value=$3,updated_at=now() WHERE s.project_id=$1 AND s.id=$2 RETURNING "+secretCols, project, id, sealed))
}

// DeleteSecret removes a secret and detaches it from every function.
func (s *Store) DeleteSecret(ctx context.Context, project, id string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM secrets WHERE project_id=$1 AND id=$2", project, id)
	if err == nil && tag.RowsAffected() == 0 {
		return missing(pgx.ErrNoRows)
	}
	return err
}

// secretPage pages secrets matching where (which uses $1 for the scope) in
// creation order after the cursor secret.
func (s *Store) secretPage(ctx context.Context, from, where, scope string, p SecretPage) ([]Secret, string, error) {
	if p.Cursor != "" {
		var ok bool
		if err := s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM "+from+" WHERE "+where+" AND s.id=$2)", scope, p.Cursor).Scan(&ok); err != nil {
			return nil, "", err
		}
		if !ok {
			return nil, "", ErrBadCursor
		}
	}
	list, err := collectSecrets(s.db.Query(ctx, "SELECT "+secretCols+" FROM "+from+" WHERE "+where+`
		AND ($2='' OR (s.created_at,s.id) > (SELECT created_at,id FROM secrets WHERE id=$2))
		AND ($3::timestamptz IS NULL OR s.created_at >= $3) AND ($4::timestamptz IS NULL OR s.created_at <= $4)
		ORDER BY s.created_at,s.id LIMIT $5`, scope, p.Cursor, p.StartAt, p.EndAt, p.Limit+1))
	if err != nil || len(list) <= p.Limit {
		return list, "", err
	}
	return list[:p.Limit], list[p.Limit-1].ID, nil
}

// Secrets lists a project's secrets.
func (s *Store) Secrets(ctx context.Context, project string, p SecretPage) ([]Secret, string, error) {
	return s.secretPage(ctx, "secrets s", "s.project_id=$1", project, p)
}

// FunctionSecrets lists the secrets attached to a function.
func (s *Store) FunctionSecrets(ctx context.Context, function string, p SecretPage) ([]Secret, string, error) {
	return s.secretPage(ctx, "secrets s JOIN function_secrets fs ON fs.secret_id=s.id", "fs.function_id=$1", function, p)
}

// AttachSecret makes a secret available to a function of the same project.
func (s *Store) AttachSecret(ctx context.Context, project, function, secret string) error {
	tag, err := s.db.Exec(ctx, `INSERT INTO function_secrets(function_id,secret_id)
		SELECT f.id,s.id FROM functions f JOIN secrets s ON s.project_id=f.project_id
		WHERE f.project_id=$1 AND f.id=$2 AND s.id=$3 ON CONFLICT DO NOTHING`, project, function, secret)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var ok bool
		if err := s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM function_secrets fs JOIN functions f ON f.id=fs.function_id WHERE f.project_id=$1 AND fs.function_id=$2 AND fs.secret_id=$3)", project, function, secret).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return missing(pgx.ErrNoRows)
		}
	}
	return nil
}

// DetachSecret removes a secret from a function.
func (s *Store) DetachSecret(ctx context.Context, project, function, secret string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM function_secrets fs USING functions f WHERE f.id=fs.function_id AND f.project_id=$1 AND fs.function_id=$2 AND fs.secret_id=$3", project, function, secret)
	if err == nil && tag.RowsAffected() == 0 {
		return missing(pgx.ErrNoRows)
	}
	return err
}

// AttachedSecrets returns every secret attached to a function, with its sealed value.
func (s *Store) AttachedSecrets(ctx context.Context, function string) ([]Secret, error) {
	return collectSecrets(s.db.Query(ctx, "SELECT "+secretCols+" FROM secrets s JOIN function_secrets fs ON fs.secret_id=s.id WHERE fs.function_id=$1 ORDER BY s.secret_key", function))
}
