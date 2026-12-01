// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package store owns the Postgres schema and all control-plane queries.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/afterfault/openbase/internal/contract"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Store is a pool of Postgres connections.
type Store struct {
	db *pgxpool.Pool
	// runEnded, when set, is called after a run reaches a final status.
	runEnded func(context.Context, Run)
}

// OnRunEnded registers fn to be called once for every run that ends, however
// it ends (API, MCP or the idle sweep). Call it before the store is shared.
func (s *Store) OnRunEnded(fn func(context.Context, Run)) { s.runEnded = fn }

// Open configures a pool without exposing a potentially credential-bearing DSN in errors.
func Open(ctx context.Context, dsn string) (*Store, error) {
	p, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, errors.New("invalid database configuration")
	}
	return &Store{db: p}, nil
}

// Close releases the pool.
func (s *Store) Close() { s.db.Close() }

// Ping checks Postgres readiness.
func (s *Store) Ping(ctx context.Context) error { return s.db.Ping(ctx) }

// Migrate serializes application of embedded, ordered migrations across processes.
func (s *Store) Migrate(ctx context.Context) error {
	files, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(1232079566)"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "CREATE TABLE IF NOT EXISTS schema_migrations (name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())"); err != nil {
			return err
		}
		for _, f := range files {
			var applied bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM schema_migrations WHERE name=$1)", f.Name()).Scan(&applied); err != nil {
				return err
			}
			if applied {
				continue
			}
			body, err := migrations.ReadFile("migrations/" + f.Name())
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, string(body)); err != nil {
				return fmt.Errorf("migration %s: %w", f.Name(), err)
			}
			if _, err = tx.Exec(ctx, "INSERT INTO schema_migrations(name) VALUES ($1)", f.Name()); err != nil {
				return err
			}
		}
		return nil
	})
}

func missing(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return contract.ErrNotFound
	}
	return err
}

// Project is the Browserbase project representation.
type Project struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	OwnerID        string    `json:"ownerId"`
	DefaultTimeout int       `json:"defaultTimeout"`
	Concurrency    int       `json:"concurrency"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
	// Privacy is the project's privacy setting (package privacy), shown by
	// GET /v1/x/privacy rather than in the Browserbase representation.
	Privacy string `json:"-"`
}

const projectCols = "p.id,p.name,p.owner_id,p.default_timeout,p.concurrency,p.created_at,p.updated_at,p.privacy"

func project(row pgx.Row) (Project, error) {
	var p Project
	err := row.Scan(&p.ID, &p.Name, &p.OwnerID, &p.DefaultTimeout, &p.Concurrency, &p.CreatedAt, &p.UpdatedAt, &p.Privacy)
	return p, missing(err)
}

// SetPrivacy saves a project's privacy setting. Sessions created afterwards
// use it.
func (s *Store) SetPrivacy(ctx context.Context, id, level string) error {
	tag, err := s.db.Exec(ctx, "UPDATE projects p SET privacy=$2,updated_at=now() WHERE p.id=$1 AND "+notDeleting, id, level)
	if err == nil && tag.RowsAffected() == 0 {
		return contract.ErrNotFound
	}
	return err
}

// CreateProject creates a project and returns its public ID.
func (s *Store) CreateProject(ctx context.Context, name string, concurrency int) (string, error) {
	var id string
	err := s.db.QueryRow(ctx, "INSERT INTO projects(name,concurrency) VALUES($1,$2) RETURNING id", name, concurrency).Scan(&id)
	return id, err
}

// AddKey associates a key digest with a project.
func (s *Store) AddKey(ctx context.Context, id, name string, digest []byte) error {
	tag, err := s.db.Exec(ctx, "INSERT INTO api_keys(digest,project_id,name) SELECT $1,p.id,$3 FROM projects p WHERE p.id=$2 AND "+notDeleting, digest, id, name)
	if err == nil && tag.RowsAffected() == 0 {
		return contract.ErrNotFound
	}
	return err
}

// Bootstrap creates the singleton default project and installs the configured key idempotently.
func (s *Store) Bootstrap(ctx context.Context, digest []byte, concurrency int) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var projectID string
		err := tx.QueryRow(ctx, `INSERT INTO projects(name,concurrency,is_default) VALUES('default',$1,true)
			ON CONFLICT(is_default) WHERE is_default DO UPDATE SET is_default=true RETURNING id`, concurrency).Scan(&projectID)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO api_keys(digest,project_id,name) VALUES($1,$2,'bootstrap')
			ON CONFLICT(digest) DO UPDATE SET name=api_keys.name WHERE api_keys.project_id=excluded.project_id`, digest, projectID)
		if err == nil && tag.RowsAffected() == 0 {
			return errors.New("bootstrap credential already belongs to a different project")
		}
		return err
	})
}

// Authenticate returns the project bound to a valid key digest.
func (s *Store) Authenticate(ctx context.Context, digest []byte) (Project, error) {
	p, err := project(s.db.QueryRow(ctx, "SELECT "+projectCols+" FROM projects p JOIN api_keys k ON k.project_id=p.id WHERE k.digest=$1 AND "+notDeleting, digest))
	if errors.Is(err, contract.ErrNotFound) {
		return p, contract.ErrUnauthorized
	}
	return p, err
}
