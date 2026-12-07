// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Mandate errors.
var (
	// ErrMandateExists: a mandate with this ID was registered already (in
	// any project), so a mandate file can be registered only once.
	ErrMandateExists = errors.New("a mandate with this id was registered already")
	// ErrUnknownSigner: the mandate's key is not one of the project's
	// active mandate signers.
	ErrUnknownSigner = errors.New("the mandate is not signed by an active mandate signer of this project")
	// ErrSignerExists: the project registered this key already.
	ErrSignerExists = errors.New("the project already has this mandate signer")
	// ErrMandateRefused: the charge is outside what the mandate has left.
	ErrMandateRefused = errors.New("the mandate does not cover this payment")
)

// MaxMandateSigners and MaxMandates bound one project's rows.
const (
	MaxMandateSigners = 100
	MaxMandates       = 1000
)

// MandateSigner is a public key a project accepts mandates from.
type MandateSigner struct {
	ProjectID string
	KeyID     string
	PublicKey []byte
	Label     string
	// ByOperator: registered with the admin key, not the project API key.
	ByOperator bool
	CreatedAt  time.Time
	RevokedAt  *time.Time
}

// Mandate is a registered mandate: the signed file and its bounds in
// minor units of Currency, with what it has spent.
type Mandate struct {
	ID         string
	ProjectID  string
	Signer     string
	Envelope   json.RawMessage
	Currency   string
	MaxMinor   int64
	PerMinor   int64
	MaxCount   int
	NotBefore  time.Time
	NotAfter   time.Time
	SpentMinor int64
	Uses       int
	CreatedAt  time.Time
	RevokedAt  *time.Time
}

// MandateCharge is one action's charge to a mandate.
type MandateCharge struct {
	SessionID     string
	ActionID      string
	MandateID     string
	AmountMinor   int64
	SpentBefore   int64
	Use           int
	RequestDigest string
	ChargedAt     time.Time
}

func unique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// AddMandateSigner registers a public key the project accepts mandates
// from. ErrSignerExists when it has it already.
func (s *Store) AddMandateSigner(ctx context.Context, k MandateSigner) (MandateSigner, error) {
	err := s.db.QueryRow(ctx, `INSERT INTO mandate_signers(project_id, key_id, public_key, label, by_operator)
		SELECT $1,$2,$3,$4,$6 WHERE (SELECT count(*) FROM mandate_signers WHERE project_id=$1) < $5
		RETURNING created_at`, k.ProjectID, k.KeyID, k.PublicKey, k.Label, MaxMandateSigners, k.ByOperator).Scan(&k.CreatedAt)
	switch {
	case unique(err):
		return k, ErrSignerExists
	case errors.Is(err, pgx.ErrNoRows):
		return k, errors.New("the project has its maximum number of mandate signers")
	}
	return k, err
}

// MandateSigners lists the project's signers, oldest first.
func (s *Store) MandateSigners(ctx context.Context, project string) ([]MandateSigner, error) {
	rows, err := s.db.Query(ctx, "SELECT "+signerCols+" FROM mandate_signers WHERE project_id=$1 ORDER BY created_at, key_id", project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (MandateSigner, error) { return scanSigner(r) })
}

const signerCols = "project_id, key_id, public_key, label, by_operator, created_at, revoked_at"

func scanSigner(r pgx.Row) (MandateSigner, error) {
	var k MandateSigner
	return k, r.Scan(&k.ProjectID, &k.KeyID, &k.PublicKey, &k.Label, &k.ByOperator, &k.CreatedAt, &k.RevokedAt)
}

// MandateSigner returns one of the project's signers.
// contract.ErrNotFound when the project has no such signer.
func (s *Store) MandateSigner(ctx context.Context, project, keyID string) (MandateSigner, error) {
	k, err := scanSigner(s.db.QueryRow(ctx, "SELECT "+signerCols+" FROM mandate_signers WHERE project_id=$1 AND key_id=$2", project, keyID))
	return k, missing(err)
}

// RevokeMandateSigner revokes a signer and, with it, every mandate it
// signed. contract.ErrNotFound when the project has no such signer.
func (s *Store) RevokeMandateSigner(ctx context.Context, project, keyID string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE mandate_signers SET revoked_at=coalesce(revoked_at, now()) WHERE project_id=$1 AND key_id=$2", project, keyID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return contract.ErrNotFound
		}
		_, err = tx.Exec(ctx, "UPDATE mandates SET revoked_at=now() WHERE project_id=$1 AND signer=$2 AND revoked_at IS NULL", project, keyID)
		return err
	})
}

const mandateCols = "id, project_id, signer, envelope, currency, max_minor, per_minor, max_count, not_before, not_after, spent_minor, uses, created_at, revoked_at"

func scanMandate(r pgx.Row) (Mandate, error) {
	var m Mandate
	err := r.Scan(&m.ID, &m.ProjectID, &m.Signer, &m.Envelope, &m.Currency, &m.MaxMinor, &m.PerMinor, &m.MaxCount, &m.NotBefore, &m.NotAfter,
		&m.SpentMinor, &m.Uses, &m.CreatedAt, &m.RevokedAt)
	return m, err
}

// AddMandate registers a verified mandate, once: ErrMandateExists when its
// ID was registered before (even if revoked since), ErrUnknownSigner when
// its signer is not an active signer of the project.
func (s *Store) AddMandate(ctx context.Context, m Mandate) (Mandate, error) {
	out, err := scanMandate(s.db.QueryRow(ctx, `INSERT INTO mandates(id, project_id, signer, envelope, currency, max_minor, per_minor, max_count, not_before, not_after)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10
		WHERE EXISTS (SELECT FROM mandate_signers WHERE project_id=$2 AND key_id=$3 AND revoked_at IS NULL)
			AND (SELECT count(*) FROM mandates WHERE project_id=$2) < $11
		RETURNING `+mandateCols, m.ID, m.ProjectID, m.Signer, m.Envelope, m.Currency, m.MaxMinor, m.PerMinor, m.MaxCount, m.NotBefore, m.NotAfter, MaxMandates))
	switch {
	case unique(err):
		return out, ErrMandateExists
	case errors.Is(err, pgx.ErrNoRows):
		var n int
		if s.db.QueryRow(ctx, "SELECT count(*) FROM mandates WHERE project_id=$1", m.ProjectID).Scan(&n) == nil && n >= MaxMandates {
			return out, errors.New("the project has its maximum number of mandates")
		}
		return out, ErrUnknownSigner
	}
	return out, err
}

// Mandate returns one of the project's mandates.
func (s *Store) Mandate(ctx context.Context, project, id string) (Mandate, error) {
	m, err := scanMandate(s.db.QueryRow(ctx, "SELECT "+mandateCols+" FROM mandates WHERE project_id=$1 AND id=$2", project, id))
	return m, missing(err)
}

// Mandates lists the project's mandates, newest first.
func (s *Store) Mandates(ctx context.Context, project string) ([]Mandate, error) {
	rows, err := s.db.Query(ctx, "SELECT "+mandateCols+" FROM mandates WHERE project_id=$1 ORDER BY created_at DESC, id", project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Mandate, error) { return scanMandate(r) })
}

// RevokeMandate revokes one of the project's mandates: it charges nothing
// from now on. Revoking twice keeps the first time.
func (s *Store) RevokeMandate(ctx context.Context, project, id string) (Mandate, error) {
	m, err := scanMandate(s.db.QueryRow(ctx, "UPDATE mandates SET revoked_at=coalesce(revoked_at, now()) WHERE project_id=$1 AND id=$2 RETURNING "+mandateCols, project, id))
	return m, missing(err)
}

// ChargeMandate charges one action's payment to a mandate, atomically: in
// one statement the mandate must be unrevoked, valid at at, in currency,
// with amount within its per-payment cap, its remaining budget and its
// remaining count, the action must still be pending, and the charge row
// makes a second charge for the same action impossible. A charge the action already has is returned as it
// is (a replayed approval charges nothing more), with charged false.
// ErrMandateRefused when the mandate does not cover the payment.
func (s *Store) ChargeMandate(ctx context.Context, project, mandate, session, action string, amount int64, currency, digest string, at time.Time) (c MandateCharge, charged bool, err error) {
	if amount <= 0 {
		return c, false, ErrMandateRefused
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// The session's safe-action lock (PutSafeAction): a report that ends
		// the action, and the refund after it, cannot pass this charge.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('safe-actions'), hashtext($1))", session); err != nil {
			return err
		}
		prior, err := charge(ctx, tx, session, action)
		if err == nil {
			c = prior
			return nil
		}
		if !errors.Is(err, contract.ErrNotFound) {
			return err
		}
		c = MandateCharge{SessionID: session, ActionID: action, MandateID: mandate, AmountMinor: amount, RequestDigest: digest, ChargedAt: at}
		err = tx.QueryRow(ctx, `UPDATE mandates SET spent_minor = spent_minor + $4, uses = uses + 1
			WHERE id=$1 AND project_id=$2 AND revoked_at IS NULL AND currency=$3
				AND not_before <= $5 AND $5 < not_after
				AND $4 <= per_minor AND spent_minor + $4 <= max_minor AND uses < max_count
				AND EXISTS (SELECT FROM safe_actions WHERE session_id=$6 AND id=$7 AND status='pending')
			RETURNING spent_minor - $4, uses`, mandate, project, currency, amount, at, session, action).Scan(&c.SpentBefore, &c.Use)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMandateRefused
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO mandate_charges(session_id, action_id, mandate_id, amount_minor, spent_before, use_no, request_digest, charged_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, session, action, mandate, amount, c.SpentBefore, c.Use, digest, at); err != nil {
			return err
		}
		charged = true
		return nil
	})
	if unique(err) {
		// A concurrent charge of the same action won; this one rolled back.
		c, err = s.MandateCharge(ctx, session, action)
		return c, false, err
	}
	return c, charged, err
}

func charge(ctx context.Context, q pgx.Tx, session, action string) (MandateCharge, error) {
	var c MandateCharge
	err := q.QueryRow(ctx, `SELECT session_id, action_id, mandate_id, amount_minor, spent_before, use_no, request_digest, charged_at
		FROM mandate_charges WHERE session_id=$1 AND action_id=$2`, session, action).
		Scan(&c.SessionID, &c.ActionID, &c.MandateID, &c.AmountMinor, &c.SpentBefore, &c.Use, &c.RequestDigest, &c.ChargedAt)
	return c, missing(err)
}

// MandateCharge returns an action's charge; contract.ErrNotFound when it
// has none.
func (s *Store) MandateCharge(ctx context.Context, session, action string) (MandateCharge, error) {
	var c MandateCharge
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		c, err = charge(ctx, tx, session, action)
		return err
	})
	return c, err
}

// RefundMandate takes back an action's charge, for an approval the agent
// definitely refused (another decision came first, or the action is
// gone), or for an action the agent reports it ended without sending
// (rejected or gone): the budget and the count it took are given back. An approval
// whose fate is unknown is never refunded, so a payment that may have
// been made stays charged. It reports whether there was a charge.
func (s *Store) RefundMandate(ctx context.Context, session, action string) (bool, error) {
	refunded := false
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var mandate string
		var amount int64
		err := tx.QueryRow(ctx, "DELETE FROM mandate_charges WHERE session_id=$1 AND action_id=$2 RETURNING mandate_id, amount_minor", session, action).Scan(&mandate, &amount)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE mandates SET spent_minor = spent_minor - $2, uses = uses - 1 WHERE id=$1", mandate, amount); err != nil {
			return err
		}
		refunded = true
		return nil
	})
	return refunded, err
}
