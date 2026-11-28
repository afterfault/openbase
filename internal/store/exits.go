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

// ErrExitExists refuses a second home exit with the same name in a project.
var ErrExitExists = errors.New("the project already has a home exit with this name")

// Exit is one home exit of a project: a machine running openbase exit that
// carries the web traffic of the sessions that choose it. Digests are SHA-256
// of the credential and of the pairing code; neither secret is stored.
type Exit struct {
	ID, ProjectID, Name string
	CredentialDigest    []byte
	PairingDigest       []byte
	PairingExpiresAt    *time.Time
	Paused              bool
	MaxConnections      int
	MaxBytesPerSec      int64
	CreatedAt           time.Time
	PairedAt            *time.Time
}

// Paired reports whether the exit has a credential.
func (e Exit) Paired() bool { return len(e.CredentialDigest) > 0 }

// ExitChange is a partial update of an exit's settings; nil leaves a field.
type ExitChange struct {
	Paused         *bool
	MaxConnections *int
	MaxBytesPerSec *int64
}

const exitCols = "id,project_id,name,credential_digest,pairing_digest,pairing_expires_at,paused,max_connections,max_bytes_per_sec,created_at,paired_at"

func scanExit(row pgx.Row) (Exit, error) {
	var e Exit
	err := row.Scan(&e.ID, &e.ProjectID, &e.Name, &e.CredentialDigest, &e.PairingDigest, &e.PairingExpiresAt,
		&e.Paused, &e.MaxConnections, &e.MaxBytesPerSec, &e.CreatedAt, &e.PairedAt)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return e, ErrExitExists
	}
	return e, missing(err)
}

// CreateExit adds an unpaired exit with a pairing code (its digest) valid
// until expires.
func (s *Store) CreateExit(ctx context.Context, projectID, name string, maxConnections int, maxBytesPerSec int64, pairingDigest []byte, expires time.Time) (Exit, error) {
	return scanExit(s.db.QueryRow(ctx, "INSERT INTO exits (project_id,name,max_connections,max_bytes_per_sec,pairing_digest,pairing_expires_at) VALUES($1,$2,$3,$4,$5,$6) RETURNING "+exitCols,
		projectID, name, maxConnections, maxBytesPerSec, pairingDigest, expires))
}

// Exits lists a project's exits by name.
func (s *Store) Exits(ctx context.Context, projectID string) ([]Exit, error) {
	rows, err := s.db.Query(ctx, "SELECT "+exitCols+" FROM exits WHERE project_id=$1 ORDER BY name", projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Exit{}
	for rows.Next() {
		e, err := scanExit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ExitByID returns a project's exit; another project's is not found.
func (s *Store) ExitByID(ctx context.Context, projectID, id string) (Exit, error) {
	return scanExit(s.db.QueryRow(ctx, "SELECT "+exitCols+" FROM exits WHERE project_id=$1 AND id=$2", projectID, id))
}

// ExitByName returns a project's exit by name.
func (s *Store) ExitByName(ctx context.Context, projectID, name string) (Exit, error) {
	return scanExit(s.db.QueryRow(ctx, "SELECT "+exitCols+" FROM exits WHERE project_id=$1 AND name=$2", projectID, name))
}

// ExitByCredential returns the exit a credential digest belongs to.
func (s *Store) ExitByCredential(ctx context.Context, digest []byte) (Exit, error) {
	return scanExit(s.db.QueryRow(ctx, "SELECT "+exitCols+" FROM exits WHERE credential_digest=$1", digest))
}

// SetExitPairing issues a new pairing code for an exit. Its current
// credential keeps working until the code is redeemed.
func (s *Store) SetExitPairing(ctx context.Context, projectID, id string, digest []byte, expires time.Time) (Exit, error) {
	return scanExit(s.db.QueryRow(ctx, "UPDATE exits SET pairing_digest=$3, pairing_expires_at=$4 WHERE project_id=$1 AND id=$2 RETURNING "+exitCols,
		projectID, id, digest, expires))
}

// RedeemExitPairing exchanges an unexpired pairing code (its digest) for a
// new credential, in one statement: the code works once, and the exit's
// previous credential stops working.
func (s *Store) RedeemExitPairing(ctx context.Context, codeDigest, credentialDigest []byte, now time.Time) (Exit, error) {
	return scanExit(s.db.QueryRow(ctx, "UPDATE exits SET credential_digest=$2, pairing_digest=NULL, pairing_expires_at=NULL, paired_at=$3 WHERE pairing_digest=$1 AND pairing_expires_at > $3 RETURNING "+exitCols,
		codeDigest, credentialDigest, now))
}

// UpdateExit changes an exit's pause state and caps.
func (s *Store) UpdateExit(ctx context.Context, projectID, id string, c ExitChange) (Exit, error) {
	return scanExit(s.db.QueryRow(ctx, "UPDATE exits SET paused=COALESCE($3,paused), max_connections=COALESCE($4,max_connections), max_bytes_per_sec=COALESCE($5,max_bytes_per_sec) WHERE project_id=$1 AND id=$2 RETURNING "+exitCols,
		projectID, id, c.Paused, c.MaxConnections, c.MaxBytesPerSec))
}

// DeleteExit removes an exit, revoking its credential and pairing code.
func (s *Store) DeleteExit(ctx context.Context, projectID, id string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM exits WHERE project_id=$1 AND id=$2", projectID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return missing(pgx.ErrNoRows)
	}
	return nil
}
