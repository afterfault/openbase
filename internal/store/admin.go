// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/contract"
)

// AdminProject is a project with its live session count.
type AdminProject struct {
	Project
	LiveSessions int `json:"liveSessions"`
}

// AdminProjects lists every project, oldest first.
func (s *Store) AdminProjects(ctx context.Context) ([]AdminProject, error) {
	rows, err := s.db.Query(ctx, "SELECT "+projectCols+`,
		(SELECT count(*) FROM sessions s WHERE s.project_id=p.id AND s.status IN ('PENDING','RUNNING'))
		FROM projects p WHERE `+notDeleting+` ORDER BY p.created_at,p.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []AdminProject{}
	for rows.Next() {
		var p AdminProject
		if err := rows.Scan(&p.ID, &p.Name, &p.OwnerID, &p.DefaultTimeout, &p.Concurrency, &p.CreatedAt, &p.UpdatedAt, &p.Privacy, &p.LiveSessions); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

// UpdateProject changes the given project settings; nil leaves one unchanged.
func (s *Store) UpdateProject(ctx context.Context, id string, name *string, concurrency, timeout *int) (Project, error) {
	return project(s.db.QueryRow(ctx, `UPDATE projects p SET name=coalesce($2,name),concurrency=coalesce($3,concurrency),
		default_timeout=coalesce($4,default_timeout),updated_at=now() WHERE id=$1 AND `+notDeleting+" RETURNING "+projectCols, id, name, concurrency, timeout))
}

// APIKey describes a key without its secret.
type APIKey struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"projectId"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
}

// Keys lists a project's API keys.
func (s *Store) Keys(ctx context.Context, project string) ([]APIKey, error) {
	var ok bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM projects p WHERE p.id=$1 AND "+notDeleting+")", project).Scan(&ok); err != nil {
		return nil, err
	}
	if !ok {
		return nil, contract.ErrNotFound
	}
	rows, err := s.db.Query(ctx, "SELECT id,project_id,name,created_at FROM api_keys WHERE project_id=$1 ORDER BY created_at,id", project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []APIKey{}
	for rows.Next() {
		var k APIKey
		if err := rows.Scan(&k.ID, &k.ProjectID, &k.Name, &k.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, k)
	}
	return list, rows.Err()
}

// CreateKey stores a new key digest for a project.
func (s *Store) CreateKey(ctx context.Context, project, name string, digest []byte) (APIKey, error) {
	var k APIKey
	err := s.db.QueryRow(ctx, "INSERT INTO api_keys(digest,project_id,name) SELECT $1,p.id,$3 FROM projects p WHERE p.id=$2 AND "+notDeleting+" RETURNING id,project_id,name,created_at",
		digest, project, name).Scan(&k.ID, &k.ProjectID, &k.Name, &k.CreatedAt)
	return k, missing(err)
}

// RevokeKey deletes a key; requests with it fail from then on.
func (s *Store) RevokeKey(ctx context.Context, id string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM api_keys WHERE id=$1", id)
	if err == nil && tag.RowsAffected() == 0 {
		return missing(pgx.ErrNoRows)
	}
	return err
}

// ProjectByID returns one project.
func (s *Store) ProjectByID(ctx context.Context, id string) (Project, error) {
	return project(s.db.QueryRow(ctx, "SELECT "+projectCols+" FROM projects p WHERE p.id=$1 AND "+notDeleting, id))
}
