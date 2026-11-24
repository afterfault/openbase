package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/contract"
)

// admitState checks the context and certificates a new session refers to and
// whether a persisting context is free. It runs inside the admission
// transaction; the caller takes the persist lock after inserting the session.
func admitState(ctx context.Context, tx pgx.Tx, p CreateParams) error {
	if p.ContextID != "" {
		var holder string
		if err := tx.QueryRow(ctx, "SELECT coalesce(locked_by,'') FROM contexts WHERE id=$1 AND project_id=$2 AND NOT deleted FOR UPDATE", p.ContextID, p.ProjectID).Scan(&holder); err != nil {
			return missing(err)
		}
		if p.ContextPersist && holder != "" {
			var live bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM sessions WHERE id=$1 AND status IN ('PENDING','RUNNING'))", holder).Scan(&live); err != nil {
				return err
			}
			if live {
				return ErrContextInUse
			}
		}
	}
	for _, id := range p.CACertificates {
		var ok bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM certificates WHERE id=$1 AND project_id=$2 AND NOT deleted)", id, p.ProjectID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return contract.ErrNotFound
		}
	}
	return nil
}
