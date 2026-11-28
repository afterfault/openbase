// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/jackc/pgx/v5"
)

// ErrBotAuthKeyLimit refuses a new key while the project already publishes
// the most keys allowed.
var ErrBotAuthKeyLimit = errors.New("the project already publishes the most bot auth keys allowed; revoke one first")

// BotAuthKey is one Web Bot Auth signing key. ID is its JWK thumbprint;
// SealedSeed is the private key, encrypted, and never leaves the control
// plane except to a signing session's agent.
type BotAuthKey struct {
	ID          string
	ProjectID   string
	PublicKey   []byte
	SealedSeed  []byte
	CreatedAt   time.Time
	ActivatesAt time.Time
	RetiresAt   *time.Time
	RevokedAt   *time.Time
}

// Key states, from creation to the end of a key's use.
const (
	BotAuthPending  = "pending"  // published, not yet used to sign
	BotAuthActive   = "active"   // published and usable
	BotAuthRetiring = "retiring" // usable until RetiresAt, then dropped
	BotAuthRetired  = "retired"  // past RetiresAt: unpublished, unused
	BotAuthRevoked  = "revoked"  // revoked: unpublished, unused
)

// Status is the key's state at now.
func (k BotAuthKey) Status(now time.Time) string {
	switch {
	case k.RevokedAt != nil:
		return BotAuthRevoked
	case k.RetiresAt != nil && !now.Before(*k.RetiresAt):
		return BotAuthRetired
	case now.Before(k.ActivatesAt):
		return BotAuthPending
	case k.RetiresAt != nil:
		return BotAuthRetiring
	}
	return BotAuthActive
}

// Published reports whether the directory lists the key at now.
func (k BotAuthKey) Published(now time.Time) bool {
	s := k.Status(now)
	return s == BotAuthPending || s == BotAuthActive || s == BotAuthRetiring
}

// Usable reports whether the key may sign at now.
func (k BotAuthKey) Usable(now time.Time) bool {
	s := k.Status(now)
	return s == BotAuthActive || s == BotAuthRetiring
}

// SigningKey picks the key a session signs with at now: the pinned one when
// id is set, else the most recently activated usable key. ok is false when
// there is none.
func SigningKey(keys []BotAuthKey, id string, now time.Time) (BotAuthKey, bool) {
	var best BotAuthKey
	found := false
	for _, k := range keys {
		if !k.Usable(now) || (id != "" && k.ID != id) {
			continue
		}
		if !found || k.ActivatesAt.After(best.ActivatesAt) || (k.ActivatesAt.Equal(best.ActivatesAt) && k.CreatedAt.After(best.CreatedAt)) {
			best, found = k, true
		}
	}
	return best, found
}

// BotAuthSettings are a project's signing defaults. Hosts and All are the
// default scope a session gets when it names none.
type BotAuthSettings struct {
	SignatureAgent string
	Format         string
	All            bool
	Hosts          []string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// BotAuthOptions are one session's signing options, fixed at creation.
// KeyID pins a key; "" follows the project's current signing key.
type BotAuthOptions struct {
	KeyID          string   `json:"keyId,omitempty"`
	SignatureAgent string   `json:"signatureAgent"`
	Format         string   `json:"format"`
	All            bool     `json:"all,omitempty"`
	Hosts          []string `json:"hosts,omitempty"`
}

const botAuthKeyCols = "id,project_id,public_key,sealed_seed,created_at,activates_at,retires_at,revoked_at"

func botAuthKey(row pgx.Row) (BotAuthKey, error) {
	var k BotAuthKey
	err := row.Scan(&k.ID, &k.ProjectID, &k.PublicKey, &k.SealedSeed, &k.CreatedAt, &k.ActivatesAt, &k.RetiresAt, &k.RevokedAt)
	return k, missing(err)
}

// lockBotAuth serialises key changes of one project, so the published-key
// limit holds.
func lockBotAuth(ctx context.Context, tx pgx.Tx, project string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('botauth-keys'), hashtext($1))", project)
	return err
}

func publishedCount(ctx context.Context, tx pgx.Tx, project string) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM botauth_keys WHERE project_id=$1 AND revoked_at IS NULL
		AND (retires_at IS NULL OR retires_at > now())`, project).Scan(&n)
	return n, err
}

// AddBotAuthKey stores a new key that activates after delay, or after first
// when the project publishes no key yet (there is no key for it to take
// over from, so verifiers have nothing cached to catch up with). It refuses
// with ErrBotAuthKeyLimit when the project already publishes limit keys.
func (s *Store) AddBotAuthKey(ctx context.Context, k BotAuthKey, first, delay time.Duration, limit int) (BotAuthKey, error) {
	var out BotAuthKey
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockBotAuth(ctx, tx, k.ProjectID); err != nil {
			return err
		}
		n, err := publishedCount(ctx, tx, k.ProjectID)
		if err != nil {
			return err
		}
		if n >= limit {
			return ErrBotAuthKeyLimit
		}
		if n == 0 {
			delay = first
		}
		out, err = insertBotAuthKey(ctx, tx, k, delay)
		return err
	})
	return out, err
}

func insertBotAuthKey(ctx context.Context, tx pgx.Tx, k BotAuthKey, delay time.Duration) (BotAuthKey, error) {
	return botAuthKey(tx.QueryRow(ctx, `INSERT INTO botauth_keys(id,project_id,public_key,sealed_seed,activates_at)
		VALUES($1,$2,$3,$4,now()+$5::bigint*interval '1 millisecond') RETURNING `+botAuthKeyCols,
		k.ID, k.ProjectID, k.PublicKey, k.SealedSeed, delay.Milliseconds()))
}

// RotateBotAuthKey adds k, activating after delay, and retires every other
// published key overlap after k activates (or earlier, if one already
// retires sooner). It returns the new key and the keys now retiring.
func (s *Store) RotateBotAuthKey(ctx context.Context, k BotAuthKey, delay, overlap time.Duration, limit int) (BotAuthKey, []BotAuthKey, error) {
	var (
		out      BotAuthKey
		retiring []BotAuthKey
	)
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockBotAuth(ctx, tx, k.ProjectID); err != nil {
			return err
		}
		n, err := publishedCount(ctx, tx, k.ProjectID)
		if err != nil {
			return err
		}
		if n >= limit {
			return ErrBotAuthKeyLimit
		}
		if out, err = insertBotAuthKey(ctx, tx, k, delay); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `UPDATE botauth_keys SET retires_at=greatest(activates_at, least(coalesce(retires_at,'infinity'), $3::timestamptz+$4::bigint*interval '1 millisecond'))
			WHERE project_id=$1 AND id<>$2 AND revoked_at IS NULL AND (retires_at IS NULL OR retires_at > now())
			RETURNING `+botAuthKeyCols, k.ProjectID, out.ID, out.ActivatesAt, overlap.Milliseconds())
		if err != nil {
			return err
		}
		retiring, err = collectBotAuthKeys(rows)
		return err
	})
	return out, retiring, err
}

func collectBotAuthKeys(rows pgx.Rows) ([]BotAuthKey, error) {
	defer rows.Close()
	out := []BotAuthKey{}
	for rows.Next() {
		k, err := botAuthKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// BotAuthKeys returns all of a project's keys, newest first, revoked and
// retired ones included.
func (s *Store) BotAuthKeys(ctx context.Context, project string) ([]BotAuthKey, error) {
	rows, err := s.db.Query(ctx, "SELECT "+botAuthKeyCols+" FROM botauth_keys WHERE project_id=$1 ORDER BY created_at DESC, id", project)
	if err != nil {
		return nil, err
	}
	return collectBotAuthKeys(rows)
}

// RevokeBotAuthKey revokes a key at once: it stops signing and leaves the
// directory. Revoking a revoked key returns it unchanged.
func (s *Store) RevokeBotAuthKey(ctx context.Context, project, id string) (BotAuthKey, error) {
	return botAuthKey(s.db.QueryRow(ctx, `UPDATE botauth_keys SET revoked_at=coalesce(revoked_at, now())
		WHERE project_id=$1 AND id=$2 RETURNING `+botAuthKeyCols, project, id))
}

// BotAuthSettings returns a project's signing settings, or nil without any.
func (s *Store) BotAuthSettings(ctx context.Context, project string) (*BotAuthSettings, error) {
	var v BotAuthSettings
	err := s.db.QueryRow(ctx, "SELECT signature_agent,format,sign_all,hosts,created_at,updated_at FROM botauth_settings WHERE project_id=$1", project).
		Scan(&v.SignatureAgent, &v.Format, &v.All, &v.Hosts, &v.CreatedAt, &v.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// SetBotAuthSettings stores a project's validated signing settings.
func (s *Store) SetBotAuthSettings(ctx context.Context, project string, v BotAuthSettings) (BotAuthSettings, error) {
	if v.Hosts == nil {
		v.Hosts = []string{}
	}
	err := s.db.QueryRow(ctx, `INSERT INTO botauth_settings(project_id,signature_agent,format,sign_all,hosts) VALUES($1,$2,$3,$4,$5)
		ON CONFLICT (project_id) DO UPDATE SET signature_agent=EXCLUDED.signature_agent, format=EXCLUDED.format, sign_all=EXCLUDED.sign_all,
		hosts=EXCLUDED.hosts, updated_at=now() RETURNING created_at,updated_at`, project, v.SignatureAgent, v.Format, v.All, v.Hosts).Scan(&v.CreatedAt, &v.UpdatedAt)
	return v, err
}

// DeleteBotAuthSettings removes a project's signing settings.
func (s *Store) DeleteBotAuthSettings(ctx context.Context, project string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM botauth_settings WHERE project_id=$1", project)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return contract.ErrNotFound
	}
	return nil
}
