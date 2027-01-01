// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/afterfault/openbase/internal/contract"
)

var (
	// ErrProjectBusy refuses an unforced deletion of a project with live sessions.
	ErrProjectBusy = errors.New("the project has live sessions; end them first or delete with force=true")
	// ErrDefaultProject refuses deleting the default project, which holds
	// OPENBASE_BOOTSTRAP_API_KEY and would be recreated at the next start.
	ErrDefaultProject = errors.New("the default project cannot be deleted")
)

// deletingCode is the SQLSTATE the refuse_deleting_project trigger (096)
// raises for a row added to a project whose deletion has started.
const deletingCode = "OB001"

// ProjectDeleted reports whether err is a write the database refused because
// the project it names is being deleted.
func ProjectDeleted(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == deletingCode
}

// ProjectDeletion is the audit record of a project deletion.
type ProjectDeletion struct {
	ProjectID    string
	Name         string
	Forced       bool
	LiveSessions int
	StartedAt    time.Time
	PurgedAt     *time.Time
	FinishedAt   *time.Time
	RemovedRows  int64
	// Resumed is set when BeginProjectDeletion found the deletion already
	// started; it is not stored.
	Resumed bool
}

const deletionCols = "project_id,name,forced,live_sessions,started_at,purged_at,finished_at,removed_rows"

func deletion(row pgx.Row) (ProjectDeletion, error) {
	var d ProjectDeletion
	err := row.Scan(&d.ProjectID, &d.Name, &d.Forced, &d.LiveSessions, &d.StartedAt, &d.PurgedAt, &d.FinishedAt, &d.RemovedRows)
	return d, err
}

// notDeleting is a condition on a projects row aliased p: no deletion of it has started.
const notDeleting = "NOT EXISTS (SELECT FROM project_deletions d WHERE d.project_id=p.id)"

// BeginProjectDeletion starts deleting a project, or resumes a deletion that
// already started (Resumed). Starting revokes the project's API keys,
// destroys its data encryption keys, so nothing stored for it can be opened
// again, and stops new sessions, keys and every other row from being added to
// it (096). It
// returns the record and the project's live sessions, which the caller ends
// before PurgeProject. Without force, a project with live sessions is refused
// with ErrProjectBusy and nothing changes. An unknown project is
// contract.ErrNotFound.
func (s *Store) BeginProjectDeletion(ctx context.Context, id string, force bool) (d ProjectDeletion, live []string, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var name string
		var isDefault bool
		projectErr := tx.QueryRow(ctx, "SELECT name,is_default FROM projects WHERE id=$1 FOR UPDATE", id).Scan(&name, &isDefault)
		if projectErr != nil && !errors.Is(projectErr, pgx.ErrNoRows) {
			return projectErr
		}
		var e error
		d, e = deletion(tx.QueryRow(ctx, "SELECT "+deletionCols+" FROM project_deletions WHERE project_id=$1 FOR UPDATE", id))
		started := e == nil
		if e != nil && !errors.Is(e, pgx.ErrNoRows) {
			return e
		}
		d.Resumed = started
		if projectErr != nil {
			if !started {
				return contract.ErrNotFound
			}
			return nil // purged already; the caller finishes the blobs
		}
		if isDefault {
			return ErrDefaultProject
		}
		rows, e := tx.Query(ctx, "SELECT id FROM sessions WHERE project_id=$1 AND status IN ('PENDING','RUNNING') ORDER BY created_at,id", id)
		if e != nil {
			return e
		}
		if live, e = pgx.CollectRows(rows, pgx.RowTo[string]); e != nil {
			return e
		}
		if len(live) > 0 && !force && (!started || !d.Forced) {
			return ErrProjectBusy
		}
		if !started {
			if d, e = deletion(tx.QueryRow(ctx, "INSERT INTO project_deletions(project_id,name,forced,live_sessions) VALUES($1,$2,$3,$4) RETURNING "+deletionCols,
				id, name, force, len(live))); e != nil {
				return e
			}
		}
		if _, e = tx.Exec(ctx, "DELETE FROM api_keys WHERE project_id=$1", id); e != nil {
			return e
		}
		// Crypto-shred: without its data keys, nothing sealed for the
		// project can be read again, wherever a copy of it survives.
		tag, e := tx.Exec(ctx, "DELETE FROM project_keys WHERE project_id=$1", id)
		if e != nil {
			return e
		}
		_, e = tx.Exec(ctx, "UPDATE project_deletions SET removed_rows=removed_rows+$2 WHERE project_id=$1", id, tag.RowsAffected())
		return e
	})
	return d, live, err
}

// purgeStep removes the rows of one table that belong to a project ($1).
type purgeStep struct {
	table, where string
	// blobs is an expression on a removed row: the text[] of blob IDs it
	// referenced. Empty for tables that reference no blobs.
	blobs string
}

const (
	ofProject  = "project_id=$1"
	inSessions = "session_id IN (SELECT id FROM sessions WHERE project_id=$1)"
)

func under(table, column string) string {
	return column + " IN (SELECT id FROM " + table + " WHERE project_id=$1)"
}

// projectPurge lists, children before parents, every table that holds rows
// of a project or of its sessions, so each removed row is counted. The
// projects row goes last, on its own. Function bundles are collected by the
// function blob sweep once nothing references them.
var projectPurge = []purgeStep{
	{"observe_chunks", inSessions, "ARRAY[blob_id]"},
	{"downloads", ofProject + " OR " + inSessions, "ARRAY[blob_id]"},
	{"cdp_logs", inSessions, ""},
	{"navigation_violations", inSessions, ""},
	{"navigation_violation_drops", inSessions, ""},
	{"receipts", inSessions, ""},
	{"mandate_charges", inSessions + " OR " + under("mandates", "mandate_id"), ""},
	{"safe_actions", inSessions, ""},
	{"session_events", inSessions, ""},
	{"session_control", inSessions, ""},
	{"tab_owners", inSessions, ""},
	{"tab_owner_log", inSessions, ""},
	{"tab_annotations", inSessions, ""},
	{"account_connects", ofProject + " OR " + inSessions, ""},
	{"replay_pages", inSessions, "segments || mp4_blob"},
	{"session_clients", inSessions, ""},
	{"session_labels", inSessions + " OR " + under("labels", "label_id"), ""},
	{"visual_baselines", ofProject, ""},
	{"site_pages", ofProject, ""},
	{"site_atlas", ofProject, ""},
	{"site_atlas_sharing", ofProject, ""},
	{"compiled_runs", ofProject, ""},
	{"compiled_versions", under("compiled_functions", "function_id"), ""},
	{"compiled_functions", ofProject, ""},
	{"mcp_artifacts", ofProject, "ARRAY[id]"},
	{"handoffs", ofProject, ""},
	{"mcp_sessions", ofProject, ""},
	{"run_steps", under("runs", "run_id"), ""},
	{"run_verdicts", under("runs", "run_id"), ""},
	{"runs", ofProject, ""},
	{"inbox_messages", under("inboxes", "inbox_id"), ""},
	{"inboxes", ofProject, ""},
	{"crash_reports", ofProject, ""},
	{"resource_maps", ofProject, "ARRAY[blob_id]"},
	{"contexts", ofProject, "ARRAY[blob_id]"},
	{"x_checkpoint_forks", under("x_checkpoints", "checkpoint_id"), ""},
	{"x_checkpoints", ofProject, ""},
	{"function_logs", under("function_builds", "build_id") + " OR " + under("function_invocations", "invocation_id"), ""},
	{"function_secrets", under("functions", "function_id"), ""},
	{"function_invocations", ofProject, ""},
	{"function_versions", ofProject, ""},
	{"function_builds", ofProject, ""},
	{"functions", ofProject, ""},
	{"secrets", ofProject, ""},
	{"secret_keypairs", ofProject, ""},
	{"webhook_deliveries", under("webhooks", "webhook_id"), ""},
	{"webhooks", ofProject, ""},
	{"sessions", ofProject, ""},
	{"labels", ofProject, ""},
	{"certificates", ofProject, ""},
	{"navigation_policies", ofProject, ""},
	{"extensions", ofProject, "ARRAY[id]"},
	{"mandates", ofProject, ""},
	{"mandate_signers", ofProject, ""},
	{"botauth_keys", ofProject, ""},
	{"botauth_settings", ofProject, ""},
	{"exits", ofProject, ""},
	{"stealth_settings", ofProject, ""},
	{"project_keys", ofProject, ""},
	{"project_key_providers", ofProject, ""},
	{"oauth_tokens", under("oauth_grants", "grant_id"), ""},
	{"oauth_grants", ofProject, ""},
	{"api_keys", ofProject, ""},
}

// run removes the step's rows, at most limit of them when limit > 0, and
// returns how many it removed and the blob IDs they referenced.
func (p purgeStep) run(ctx context.Context, tx pgx.Tx, id string, limit int) (int64, []string, error) {
	where, args := "("+p.where+")", []any{id}
	if limit > 0 {
		where = "ctid = ANY(ARRAY(SELECT ctid FROM " + p.table + " WHERE " + where + " LIMIT $2))"
		args = append(args, limit)
	}
	q := "DELETE FROM " + p.table + " WHERE " + where
	if p.blobs == "" {
		tag, err := tx.Exec(ctx, q, args...)
		return tag.RowsAffected(), nil, err
	}
	rows, err := tx.Query(ctx, q+" RETURNING array_remove("+p.blobs+",NULL)", args...)
	if err != nil {
		return 0, nil, err
	}
	lists, err := pgx.CollectRows(rows, pgx.RowTo[[]string])
	if err != nil {
		return 0, nil, err
	}
	var blobs []string
	for _, l := range lists {
		for _, b := range l {
			if b != "" {
				blobs = append(blobs, b)
			}
		}
	}
	return int64(len(lists)), blobs, nil
}

// purgeBatch is how many rows of one table each committed batch removes.
var purgeBatch = 5000

// purgeBatched runs after every committed batch; tests interrupt the purge from it.
var purgeBatched = func() {}

// PurgeProject removes every row of a project whose deletion has started and
// whose sessions have all ended, then the project itself. Large tables go in
// committed batches that keep their blob IDs and row counts on the deletion
// record, so an interrupted purge loses nothing and a repeat call carries on
// where it stopped. A last transaction locks the project and its sessions
// (late writers to them wait, then find them gone), removes what is left and
// marks the record purged. It returns the blob IDs the removed rows
// referenced; the caller removes them and calls FinishProjectDeletion. A
// purge that already happened returns the blobs it left. A project that still
// has live sessions is ErrProjectBusy.
func (s *Store) PurgeProject(ctx context.Context, id string) ([]string, error) {
	var purged, live bool
	if err := s.db.QueryRow(ctx, "SELECT purged_at IS NOT NULL,EXISTS (SELECT FROM sessions WHERE project_id=$1 AND status IN ('PENDING','RUNNING')) FROM project_deletions WHERE project_id=$1",
		id).Scan(&purged, &live); err != nil {
		return nil, missing(err)
	}
	if live && !purged {
		return nil, ErrProjectBusy
	}
	for _, p := range projectPurge {
		if purged || p.table == "sessions" {
			// Rows of sessions can still arrive from their agents; the last
			// transaction removes them with the project.
			continue
		}
		for {
			n, done, err := s.purgeBatchOf(ctx, id, p)
			if err != nil {
				return nil, err
			}
			purgeBatched()
			purged = done
			if done || n < int64(purgeBatch) {
				break
			}
		}
	}
	var blobs []string
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if e := tx.QueryRow(ctx, "SELECT purged_at IS NOT NULL,blobs FROM project_deletions WHERE project_id=$1 FOR UPDATE", id).Scan(&purged, &blobs); e != nil {
			return missing(e)
		}
		if purged {
			return nil
		}
		if _, e := tx.Exec(ctx, "SELECT FROM projects WHERE id=$1 FOR UPDATE", id); e != nil {
			return e
		}
		if _, e := tx.Exec(ctx, "SELECT FROM sessions WHERE project_id=$1 ORDER BY id FOR UPDATE", id); e != nil {
			return e
		}
		if e := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM sessions WHERE project_id=$1 AND status IN ('PENDING','RUNNING'))", id).Scan(&live); e != nil {
			return e
		}
		if live {
			return ErrProjectBusy
		}
		var removed int64
		for _, p := range projectPurge {
			n, b, e := p.run(ctx, tx, id, 0)
			if e != nil {
				return e
			}
			removed += n
			blobs = append(blobs, b...)
		}
		tag, e := tx.Exec(ctx, "DELETE FROM projects WHERE id=$1", id)
		if e != nil {
			return e
		}
		removed += tag.RowsAffected()
		_, e = tx.Exec(ctx, "UPDATE project_deletions SET purged_at=now(),blobs=$2,removed_rows=removed_rows+$3 WHERE project_id=$1", id, blobs, removed)
		return e
	})
	return blobs, err
}

// purgeBatchOf removes one committed batch of a step's rows and records their
// blobs and count on the deletion record. done reports a purge that finished
// meanwhile.
func (s *Store) purgeBatchOf(ctx context.Context, id string, p purgeStep) (n int64, done bool, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if e := tx.QueryRow(ctx, "SELECT purged_at IS NOT NULL FROM project_deletions WHERE project_id=$1 FOR UPDATE", id).Scan(&done); e != nil || done {
			return missing(e)
		}
		var blobs []string
		var e error
		if n, blobs, e = p.run(ctx, tx, id, purgeBatch); e != nil || n == 0 {
			return e
		}
		_, e = tx.Exec(ctx, "UPDATE project_deletions SET blobs=blobs||$2::text[],removed_rows=removed_rows+$3 WHERE project_id=$1", id, blobs, n)
		return e
	})
	return n, done, err
}

// FinishProjectDeletion marks a purged project's blobs removed and returns
// the final audit record.
func (s *Store) FinishProjectDeletion(ctx context.Context, id string) (ProjectDeletion, error) {
	d, err := deletion(s.db.QueryRow(ctx, "UPDATE project_deletions SET finished_at=coalesce(finished_at,now()),blobs='{}' WHERE project_id=$1 AND purged_at IS NOT NULL RETURNING "+deletionCols, id))
	return d, missing(err)
}

// ProjectSessions returns which of ids are sessions of project.
func (s *Store) ProjectSessions(ctx context.Context, project string, ids []string) ([]string, error) {
	rows, err := s.db.Query(ctx, "SELECT id FROM sessions WHERE project_id=$1 AND id=ANY($2) ORDER BY id", project, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// EndProjectFunctionWork fails a project's unfinished builds and invocations,
// so no lease keeps their job containers, and returns how many it ended.
func (s *Store) EndProjectFunctionWork(ctx context.Context, project string) (int64, error) {
	var n int64
	for _, table := range []string{"function_builds", "function_invocations"} {
		tag, err := s.db.Exec(ctx, "UPDATE "+table+" SET status='FAILED',cause_code='PROJECT_DELETED',cause_message='the project was deleted',"+
			"started_at=coalesce(started_at,now()),ended_at=now(),updated_at=now(),lease_until=now()-interval '1 second' "+
			"WHERE project_id=$1 AND status IN ('PENDING','RUNNING')", project)
		if err != nil {
			return n, err
		}
		n += tag.RowsAffected()
	}
	return n, nil
}
