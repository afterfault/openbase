package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Extension describes a published browser extension.
type Extension struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"projectId"`
	FileName  string    `json:"fileName"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

const extCols = "id,project_id,file_name,created_at,updated_at"

func extension(row pgx.Row) (Extension, error) {
	var e Extension
	err := row.Scan(&e.ID, &e.ProjectID, &e.FileName, &e.CreatedAt, &e.UpdatedAt)
	return e, missing(err)
}

// AddExtension publishes metadata after the blob has been written.
func (s *Store) AddExtension(ctx context.Context, id, project, name string) (Extension, error) {
	return extension(s.db.QueryRow(ctx, "INSERT INTO extensions(id,project_id,file_name) VALUES($1,$2,$3) RETURNING "+extCols, id, project, name))
}

// Extension returns metadata scoped to the authenticated project.
func (s *Store) Extension(ctx context.Context, project, id string) (Extension, error) {
	return extension(s.db.QueryRow(ctx, "SELECT "+extCols+" FROM extensions WHERE project_id=$1 AND id=$2 AND NOT deleted", project, id))
}

// DeleteExtension hides an archive immediately. An already admitted agent can finish its download.
func (s *Store) DeleteExtension(ctx context.Context, project, id string) error {
	_, err := extension(s.db.QueryRow(ctx, "UPDATE extensions SET deleted=true WHERE project_id=$1 AND id=$2 AND NOT deleted RETURNING "+extCols, project, id))
	return err
}

// CollectExtensions removes retired blobs after the last attached session ends.
// Keeping the tombstone until removal succeeds permits retry after a crash.
func (s *Store) CollectExtensions(ctx context.Context, remove func(context.Context, string) error) error {
	rows, err := s.db.Query(ctx, `SELECT id FROM extensions e WHERE deleted AND NOT EXISTS
		(SELECT FROM sessions s WHERE s.extension_id=e.id AND s.status IN ('PENDING','RUNNING')) LIMIT 100`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := remove(ctx, id); err != nil {
			return err
		}
		if _, err := s.db.Exec(ctx, "DELETE FROM extensions WHERE deleted AND id=$1", id); err != nil {
			return err
		}
	}
	return nil
}
