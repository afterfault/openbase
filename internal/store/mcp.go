// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/contract"
)

// MCPEvaluate reports whether the project lets MCP clients run arbitrary
// JavaScript in its sessions.
func (s *Store) MCPEvaluate(ctx context.Context, project string) (bool, error) {
	var on bool
	err := s.db.QueryRow(ctx, "SELECT mcp_evaluate FROM projects WHERE id=$1", project).Scan(&on)
	return on, missing(err)
}

// SetMCPEvaluate changes the project's evaluate gate.
func (s *Store) SetMCPEvaluate(ctx context.Context, project string, on bool) error {
	tag, err := s.db.Exec(ctx, "UPDATE projects SET mcp_evaluate=$2,updated_at=now() WHERE id=$1", project, on)
	if err == nil && tag.RowsAffected() == 0 {
		return contract.ErrNotFound
	}
	return err
}

// Artifact is a file the MCP server produced for an agent. Its blob ID is its ID.
type Artifact struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"-"`
	SessionID   string    `json:"sessionId,omitempty"`
	Kind        string    `json:"kind"`
	Name        string    `json:"name"`
	ContentType string    `json:"contentType"`
	Size        int64     `json:"size"`
	CreatedAt   time.Time `json:"createdAt"`
}

const artifactCols = "id,project_id,coalesce(session_id,''),kind,name,content_type,size,created_at"

func artifact(row pgx.Row) (Artifact, error) {
	var a Artifact
	err := row.Scan(&a.ID, &a.ProjectID, &a.SessionID, &a.Kind, &a.Name, &a.ContentType, &a.Size, &a.CreatedAt)
	return a, missing(err)
}

// CreateArtifact records a stored blob.
func (s *Store) CreateArtifact(ctx context.Context, a Artifact) (Artifact, error) {
	return artifact(s.db.QueryRow(ctx, `INSERT INTO mcp_artifacts(id,project_id,session_id,kind,name,content_type,size)
		VALUES($1,$2,nullif($3,''),$4,$5,$6,$7) RETURNING `+artifactCols, a.ID, a.ProjectID, a.SessionID, a.Kind, a.Name, a.ContentType, a.Size))
}

// Artifact returns one of the project's artifacts.
func (s *Store) Artifact(ctx context.Context, project, id string) (Artifact, error) {
	return artifact(s.db.QueryRow(ctx, "SELECT "+artifactCols+" FROM mcp_artifacts WHERE project_id=$1 AND id=$2", project, id))
}

// ArtifactByID returns an artifact for a request authorized by a signed link.
func (s *Store) ArtifactByID(ctx context.Context, id string) (Artifact, error) {
	return artifact(s.db.QueryRow(ctx, "SELECT "+artifactCols+" FROM mcp_artifacts WHERE id=$1", id))
}

// Shot is one image of a visual baseline set.
type Shot struct {
	Shot       string    `json:"shot"`
	ArtifactID string    `json:"artifactId"`
	Width      int       `json:"width"`
	Height     int       `json:"height"`
	CreatedAt  time.Time `json:"createdAt"`
}

// SaveBaseline puts shots into the named baseline set, replacing shots of the
// same name and keeping the others. Saves to one set are serialized, so
// concurrent saves of different shots both land. The artifacts of replaced
// shots are deleted; their IDs are returned so the caller can remove the
// blobs. total is the set's size afterwards.
func (s *Store) SaveBaseline(ctx context.Context, project, name string, shots []Shot) (removed []string, total int, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		removed, total = nil, 0
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('baseline/'||$1||'/'||$2, 0))", project, name); err != nil {
			return err
		}
		var old []string
		for _, sh := range shots {
			var prev string
			err := tx.QueryRow(ctx, `SELECT artifact_id FROM visual_baselines WHERE project_id=$1 AND name=$2 AND shot=$3`,
				project, name, sh.Shot).Scan(&prev)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if prev != "" && prev != sh.ArtifactID {
				old = append(old, prev)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO visual_baselines(project_id,name,shot,artifact_id,width,height)
				VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT (project_id,name,shot) DO UPDATE SET
				artifact_id=excluded.artifact_id, width=excluded.width, height=excluded.height, created_at=now()`,
				project, name, sh.Shot, sh.ArtifactID, sh.Width, sh.Height); err != nil {
				return err
			}
		}
		if len(old) > 0 {
			rows, err := tx.Query(ctx, `DELETE FROM mcp_artifacts a WHERE a.project_id=$1 AND a.id=ANY($2)
				AND NOT EXISTS (SELECT 1 FROM visual_baselines v WHERE v.artifact_id=a.id) RETURNING a.id`, project, old)
			if err != nil {
				return err
			}
			if removed, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
				return err
			}
		}
		return tx.QueryRow(ctx, "SELECT count(*) FROM visual_baselines WHERE project_id=$1 AND name=$2", project, name).Scan(&total)
	})
	return removed, total, err
}

// Baseline returns the shots of a named baseline set; ErrNotFound when it has none.
func (s *Store) Baseline(ctx context.Context, project, name string) ([]Shot, error) {
	rows, err := s.db.Query(ctx, `SELECT shot,artifact_id,width,height,created_at FROM visual_baselines
		WHERE project_id=$1 AND name=$2 ORDER BY shot`, project, name)
	if err != nil {
		return nil, err
	}
	shots, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Shot, error) {
		var sh Shot
		err := r.Scan(&sh.Shot, &sh.ArtifactID, &sh.Width, &sh.Height, &sh.CreatedAt)
		return sh, err
	})
	if err == nil && len(shots) == 0 {
		err = contract.ErrNotFound
	}
	return shots, err
}

// BaselineNames lists the project's baseline set names.
func (s *Store) BaselineNames(ctx context.Context, project string) ([]string, error) {
	rows, err := s.db.Query(ctx, "SELECT DISTINCT name FROM visual_baselines WHERE project_id=$1 ORDER BY name", project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Handoff is a time-limited link that lets a person watch or take over a session.
type Handoff struct {
	ID         string     `json:"id"`
	ProjectID  string     `json:"-"`
	SessionID  string     `json:"sessionId"`
	Message    string     `json:"message"`
	AllowInput bool       `json:"allowInput"`
	ExpiresAt  time.Time  `json:"expiresAt"`
	DoneAt     *time.Time `json:"doneAt,omitempty"`
	Note       string     `json:"note,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	// ByAgent: an MCP tool made the link, so the agent has it too. It is
	// part of the link's secret, not a column.
	ByAgent bool `json:"-"`
}

const handoffCols = "id,project_id,session_id,message,allow_input,expires_at,done_at,note,created_at"

func handoff(row pgx.Row) (Handoff, error) {
	var h Handoff
	err := row.Scan(&h.ID, &h.ProjectID, &h.SessionID, &h.Message, &h.AllowInput, &h.ExpiresAt, &h.DoneAt, &h.Note, &h.CreatedAt)
	return h, missing(err)
}

// CreateHandoff stores a handoff whose secret has the given digest.
func (s *Store) CreateHandoff(ctx context.Context, h Handoff, digest []byte) (Handoff, error) {
	return handoff(s.db.QueryRow(ctx, `INSERT INTO handoffs(project_id,session_id,digest,message,allow_input,expires_at)
		VALUES($1,$2,$3,$4,$5,$6) RETURNING `+handoffCols, h.ProjectID, h.SessionID, digest, h.Message, h.AllowInput, h.ExpiresAt))
}

// HandoffByDigest resolves an unexpired handoff secret.
func (s *Store) HandoffByDigest(ctx context.Context, id string, digest []byte) (Handoff, error) {
	return handoff(s.db.QueryRow(ctx, "SELECT "+handoffCols+" FROM handoffs WHERE id=$1 AND digest=$2 AND expires_at>now()", id, digest))
}

// Handoff returns one of the project's handoffs.
func (s *Store) Handoff(ctx context.Context, project, id string) (Handoff, error) {
	return handoff(s.db.QueryRow(ctx, "SELECT "+handoffCols+" FROM handoffs WHERE project_id=$1 AND id=$2", project, id))
}

// RevokeLinks invalidates every live-view and recording link of one of the
// project's sessions and ends its open handoffs. It returns the session's
// new link epoch.
func (s *Store) RevokeLinks(ctx context.Context, project, id string) (epoch int64, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "UPDATE sessions SET link_epoch=link_epoch+1 WHERE project_id=$1 AND id=$2 RETURNING "+linkEpoch, project, id).Scan(&epoch); err != nil {
			return missing(err)
		}
		_, err := tx.Exec(ctx, "UPDATE handoffs SET done_at=now(), note=CASE WHEN note='' THEN 'links revoked' ELSE note END WHERE session_id=$1 AND done_at IS NULL", id)
		return err
	})
	return epoch, err
}

// RevokeProjectLinks invalidates every live-view and recording link issued
// so far for any of the project's sessions, and ends their open handoffs. It
// returns the project's new link epoch.
func (s *Store) RevokeProjectLinks(ctx context.Context, project string) (epoch int64, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "UPDATE projects SET link_epoch=link_epoch+1 WHERE id=$1 RETURNING link_epoch", project).Scan(&epoch); err != nil {
			return missing(err)
		}
		_, err := tx.Exec(ctx, "UPDATE handoffs SET done_at=now(), note=CASE WHEN note='' THEN 'links revoked' ELSE note END WHERE project_id=$1 AND done_at IS NULL", project)
		return err
	})
	return epoch, err
}

// LinkEpoch returns the epoch a session's links are signed for now.
func (s *Store) LinkEpoch(ctx context.Context, id string) (epoch int64, err error) {
	err = missing(s.db.QueryRow(ctx, "SELECT "+linkEpoch+" FROM sessions WHERE id=$1", id).Scan(&epoch))
	return epoch, err
}

// FinishHandoff marks a handoff done; later calls keep the first note.
func (s *Store) FinishHandoff(ctx context.Context, id, note string) (Handoff, error) {
	return handoff(s.db.QueryRow(ctx, `UPDATE handoffs SET done_at=coalesce(done_at,now()),
		note=CASE WHEN done_at IS NULL THEN $2 ELSE note END WHERE id=$1 RETURNING `+handoffCols, id, note))
}
