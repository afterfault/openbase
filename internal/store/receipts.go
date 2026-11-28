// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Receipt errors.
var (
	// ErrChoiceSealed: the action's choice record is sealed already.
	ErrChoiceSealed = errors.New("the action's choice is already sealed")
	// ErrConfirmed: the action's approval is recorded already.
	ErrConfirmed = errors.New("the action's approval is already recorded")
)

// ReceiptDraft is what a receipt is made of before it is issued: the
// sealed choice and the control plane's record of the approval (both JSON,
// either nil when absent), and whether the receipt was issued.
type ReceiptDraft struct {
	Choice       json.RawMessage
	Confirmation json.RawMessage
	Issued       bool
}

// SealChoice stores an action's sealed choice record once.
func (s *Store) SealChoice(ctx context.Context, session, action string, choice []byte) error {
	tag, err := s.db.Exec(ctx, `INSERT INTO receipts(session_id, action_id, choice) VALUES($1,$2,$3)
		ON CONFLICT (session_id, action_id) DO UPDATE SET choice=EXCLUDED.choice
		WHERE receipts.choice IS NULL AND receipts.confirmation IS NULL`, session, action, choice)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrChoiceSealed
	}
	return nil
}

// ReceiptDraft returns an action's draft; contract.ErrNotFound when there
// is none.
func (s *Store) ReceiptDraft(ctx context.Context, session, action string) (ReceiptDraft, error) {
	var d ReceiptDraft
	err := s.db.QueryRow(ctx, "SELECT choice, confirmation, id IS NOT NULL FROM receipts WHERE session_id=$1 AND action_id=$2", session, action).
		Scan(&d.Choice, &d.Confirmation, &d.Issued)
	return d, missing(err)
}

// Confirm records an approval: the confirmation, and choice as the sealed
// choice unless one was sealed already. It returns the choice that stands.
// ErrConfirmed when an approval was recorded already.
func (s *Store) Confirm(ctx context.Context, session, action string, choice, confirmation []byte) (json.RawMessage, error) {
	var out json.RawMessage
	err := s.db.QueryRow(ctx, `INSERT INTO receipts(session_id, action_id, choice, confirmation) VALUES($1,$2,$3,$4)
		ON CONFLICT (session_id, action_id) DO UPDATE SET choice=coalesce(receipts.choice, EXCLUDED.choice), confirmation=EXCLUDED.confirmation
		WHERE receipts.confirmation IS NULL
		RETURNING choice`, session, action, choice, confirmation).Scan(&out)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConfirmed
	}
	return out, err
}

// Unconfirm takes back an approval the agent refused (another decision
// came first, or it holds no such action): the confirmation goes, and a
// choice taken from the page with it. An approval whose fate is unknown
// (the call failed) is never taken back, so no choice can be sealed
// after the request may have been sent.
func (s *Store) Unconfirm(ctx context.Context, session, action string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE receipts SET confirmation=NULL,
			choice=CASE WHEN choice->'record'->>'source' = 'page' THEN NULL ELSE choice END
			WHERE session_id=$1 AND action_id=$2 AND id IS NULL`, session, action); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM receipts WHERE session_id=$1 AND action_id=$2 AND choice IS NULL AND confirmation IS NULL", session, action)
		return err
	})
}

// IssueReceipt stores an action's signed receipt once. It reports false
// when the action has no recorded approval or a receipt already.
func (s *Store) IssueReceipt(ctx context.Context, session, action, id string, salt, envelope []byte, issued time.Time) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE receipts SET id=$3, request_salt=$4, envelope=$5, issued_at=$6
		WHERE session_id=$1 AND action_id=$2 AND id IS NULL AND confirmation IS NOT NULL AND choice IS NOT NULL`,
		session, action, id, nullBytes(salt), envelope, issued)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// DeleteReceipt removes one signed receipt of a session, with its salt.
// contract.ErrNotFound when the session has no such receipt.
func (s *Store) DeleteReceipt(ctx context.Context, session, id string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM receipts WHERE session_id=$1 AND id=$2", session, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return missing(pgx.ErrNoRows)
	}
	return nil
}

// Receipts returns a session's signed receipts, oldest first.
func (s *Store) Receipts(ctx context.Context, session string) ([]json.RawMessage, error) {
	rows, err := s.db.Query(ctx, "SELECT envelope FROM receipts WHERE session_id=$1 AND id IS NOT NULL ORDER BY seq", session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var raw json.RawMessage
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	return out, rows.Err()
}

// Receipt returns one signed receipt of a session.
func (s *Store) Receipt(ctx context.Context, session, id string) (json.RawMessage, error) {
	var raw json.RawMessage
	err := s.db.QueryRow(ctx, "SELECT envelope FROM receipts WHERE session_id=$1 AND id=$2", session, id).Scan(&raw)
	return raw, missing(err)
}
