package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/contract"
)

var (
	// ErrProjectBusy refuses an unforced deletion of a project with live sessions.
	ErrProjectBusy = errors.New("the project has live sessions; end them first or delete with force=true")
	// ErrDefaultProject refuses deleting the default project, which holds
	// OPENBASE_BOOTSTRAP_API_KEY and would be recreated at the next start.
	ErrDefaultProject = errors.New("the default project cannot be deleted")
)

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
// already started. Starting revokes the project's API keys and stops new
// sessions from being admitted. It returns the record and the project's live
// sessions, which the caller ends before PurgeProject. Without force, a
// project with live sessions is refused with ErrProjectBusy and nothing
// changes. An unknown project is contract.ErrNotFound.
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
		_, e = tx.Exec(ctx, "DELETE FROM api_keys WHERE project_id=$1", id)
		return e
	})
	return d, live, err
}

// projectPurge lists, in order, the statements that remove a project's rows.
// Each returns the blob IDs its rows referenced (NULL when they had none).
// Rows not listed go with the project through ON DELETE CASCADE (secrets,
// webhooks, functions, checkpoints) or with their parent (runs, inboxes,
// labels, sessions). Function bundles are collected by the function blob
// sweep once nothing references them.
var projectPurge = []string{
	"DELETE FROM observe_chunks WHERE session_id IN (SELECT id FROM sessions WHERE project_id=$1) RETURNING blob_id",
	"DELETE FROM downloads WHERE project_id=$1 OR session_id IN (SELECT id FROM sessions WHERE project_id=$1) RETURNING blob_id",
	"DELETE FROM cdp_logs WHERE session_id IN (SELECT id FROM sessions WHERE project_id=$1) RETURNING NULL::text",
	"DELETE FROM navigation_violations WHERE session_id IN (SELECT id FROM sessions WHERE project_id=$1) RETURNING NULL::text",
	"DELETE FROM navigation_violation_drops WHERE session_id IN (SELECT id FROM sessions WHERE project_id=$1) RETURNING NULL::text",
	"DELETE FROM replay_pages WHERE session_id IN (SELECT id FROM sessions WHERE project_id=$1) RETURNING mp4_blob",
	"DELETE FROM visual_baselines WHERE project_id=$1 RETURNING NULL::text",
	"DELETE FROM mcp_artifacts WHERE project_id=$1 RETURNING id",
	"DELETE FROM handoffs WHERE project_id=$1 RETURNING NULL::text",
	"DELETE FROM runs WHERE project_id=$1 RETURNING NULL::text",
	"DELETE FROM inboxes WHERE project_id=$1 RETURNING NULL::text",
	"DELETE FROM crash_reports WHERE project_id=$1 RETURNING NULL::text",
	"DELETE FROM resource_maps WHERE project_id=$1 RETURNING blob_id",
	"DELETE FROM contexts WHERE project_id=$1 RETURNING blob_id",
	"DELETE FROM x_checkpoints WHERE project_id=$1 RETURNING NULL::text",
	"DELETE FROM sessions WHERE project_id=$1 RETURNING NULL::text",
	"DELETE FROM labels WHERE project_id=$1 RETURNING NULL::text",
	"DELETE FROM certificates WHERE project_id=$1 RETURNING NULL::text",
	"DELETE FROM navigation_policies WHERE project_id=$1 RETURNING NULL::text",
	"DELETE FROM extensions WHERE project_id=$1 RETURNING id",
	"DELETE FROM api_keys WHERE project_id=$1 RETURNING NULL::text",
	"DELETE FROM projects WHERE id=$1 RETURNING NULL::text",
}

// PurgeProject removes every row of a project whose deletion has started and
// whose sessions have all ended, then the project itself, in one
// transaction. The blob IDs those rows referenced are kept on the deletion
// record and returned; the caller removes them and calls
// FinishProjectDeletion. A purge that already happened returns the blobs it
// left. A project that still has live sessions is ErrProjectBusy.
func (s *Store) PurgeProject(ctx context.Context, id string) (blobs []string, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var purged bool
		if e := tx.QueryRow(ctx, "SELECT purged_at IS NOT NULL,blobs FROM project_deletions WHERE project_id=$1 FOR UPDATE", id).Scan(&purged, &blobs); e != nil {
			return missing(e)
		}
		if purged {
			return nil
		}
		var live bool
		if e := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM sessions WHERE project_id=$1 AND status IN ('PENDING','RUNNING'))", id).Scan(&live); e != nil {
			return e
		}
		if live {
			return ErrProjectBusy
		}
		// Replay segments are an array per page; collect them before the rows go.
		rows, e := tx.Query(ctx, "SELECT unnest(segments) FROM replay_pages WHERE session_id IN (SELECT id FROM sessions WHERE project_id=$1)", id)
		if e != nil {
			return e
		}
		segments, e := pgx.CollectRows(rows, pgx.RowTo[string])
		if e != nil {
			return e
		}
		blobs = append(blobs, segments...)
		var removed int64
		for _, q := range projectPurge {
			rows, e := tx.Query(ctx, q, id)
			if e != nil {
				return e
			}
			ids, e := pgx.CollectRows(rows, pgx.RowTo[*string])
			if e != nil {
				return e
			}
			removed += int64(len(ids))
			for _, b := range ids {
				if b != nil && *b != "" {
					blobs = append(blobs, *b)
				}
			}
		}
		_, e = tx.Exec(ctx, "UPDATE project_deletions SET purged_at=now(),blobs=$2,removed_rows=$3 WHERE project_id=$1", id, blobs, removed)
		return e
	})
	return blobs, err
}

// FinishProjectDeletion marks a purged project's blobs removed and returns
// the final audit record.
func (s *Store) FinishProjectDeletion(ctx context.Context, id string) (ProjectDeletion, error) {
	d, err := deletion(s.db.QueryRow(ctx, "UPDATE project_deletions SET finished_at=coalesce(finished_at,now()),blobs='{}' WHERE project_id=$1 AND purged_at IS NOT NULL RETURNING "+deletionCols, id))
	return d, missing(err)
}
