// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrLabelExists means the project already has a label with that name.
var ErrLabelExists = errors.New("a label with this name already exists")

// Label is a project-scoped session tag.
type Label struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"projectId"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

const labelCols = "id,project_id,name,created_at,updated_at"

func scanLabel(row pgx.Row) (Label, error) {
	var l Label
	err := row.Scan(&l.ID, &l.ProjectID, &l.Name, &l.CreatedAt, &l.UpdatedAt)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return l, ErrLabelExists
	}
	return l, missing(err)
}

func collectLabels(rows pgx.Rows) ([]Label, error) {
	defer rows.Close()
	list := []Label{}
	for rows.Next() {
		l, err := scanLabel(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, l)
	}
	return list, rows.Err()
}

// CreateLabel adds a label to a project.
func (s *Store) CreateLabel(ctx context.Context, project, name string) (Label, error) {
	return scanLabel(s.db.QueryRow(ctx, "INSERT INTO labels(project_id,name) VALUES($1,$2) RETURNING "+labelCols, project, name))
}

// RenameLabel changes a label's name; its session assignments follow it.
func (s *Store) RenameLabel(ctx context.Context, project, id, name string) (Label, error) {
	return scanLabel(s.db.QueryRow(ctx, "UPDATE labels SET name=$3,updated_at=now() WHERE project_id=$1 AND id=$2 RETURNING "+labelCols, project, id, name))
}

// DeleteLabel removes a label and its session assignments.
func (s *Store) DeleteLabel(ctx context.Context, project, id string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM labels WHERE project_id=$1 AND id=$2", project, id)
	if err == nil && tag.RowsAffected() == 0 {
		return missing(pgx.ErrNoRows)
	}
	return err
}

// Labels returns up to limit labels after the cursor label, oldest first, and
// the cursor for the next page ("" when there is none).
func (s *Store) Labels(ctx context.Context, project, cursor string, limit int) ([]Label, string, error) {
	rows, err := s.db.Query(ctx, "SELECT "+labelCols+` FROM labels WHERE project_id=$1
		AND ($2='' OR (created_at,id) > (SELECT created_at,id FROM labels WHERE project_id=$1 AND id=$2))
		ORDER BY created_at,id LIMIT $3`, project, cursor, limit+1)
	if err != nil {
		return nil, "", err
	}
	list, err := collectLabels(rows)
	if err != nil || len(list) <= limit {
		return list, "", err
	}
	return list[:limit], list[limit-1].ID, nil
}

// LabelExists reports whether a cursor names a label of the project.
func (s *Store) LabelExists(ctx context.Context, project, id string) (bool, error) {
	var ok bool
	err := s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM labels WHERE project_id=$1 AND id=$2)", project, id).Scan(&ok)
	return ok, err
}

// assignLabels replaces a session's labels with the named ones, creating
// names the project does not have yet.
func assignLabels(ctx context.Context, tx pgx.Tx, project, session string, names []string) error {
	if _, err := tx.Exec(ctx, "DELETE FROM session_labels WHERE session_id=$1", session); err != nil {
		return err
	}
	if len(names) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, "INSERT INTO labels(project_id,name) SELECT $1,unnest($2::text[]) ON CONFLICT DO NOTHING", project, names); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO session_labels(session_id,label_id)
		SELECT $2,id FROM labels WHERE project_id=$1 AND name=ANY($3::text[]) ON CONFLICT DO NOTHING`, project, session, names)
	return err
}

// SetSessionLabels replaces a project session's labels and returns them.
func (s *Store) SetSessionLabels(ctx context.Context, project, session string, names []string) ([]Label, error) {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM sessions WHERE project_id=$1 AND id=$2)", project, session).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return missing(pgx.ErrNoRows)
		}
		if err := assignLabels(ctx, tx, project, session, names); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE sessions SET labels=$2,updated_at=now() WHERE id=$1", session, names)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.SessionLabels(ctx, session)
}

// SessionLabels returns a session's labels by name.
func (s *Store) SessionLabels(ctx context.Context, session string) ([]Label, error) {
	rows, err := s.db.Query(ctx, "SELECT l.id,l.project_id,l.name,l.created_at,l.updated_at FROM labels l JOIN session_labels sl ON sl.label_id=l.id WHERE sl.session_id=$1 ORDER BY l.name", session)
	if err != nil {
		return nil, err
	}
	return collectLabels(rows)
}

// Usage is a project's metered consumption.
type Usage struct {
	BrowserMinutes int64 `json:"browserMinutes"`
	ProxyBytes     int64 `json:"proxyBytes"`
}

// ProjectUsage sums browser time, in whole minutes per session rounded up, from
// the first healthy observation to the end (or now), and egress proxy bytes.
func (s *Store) ProjectUsage(ctx context.Context, project string) (Usage, error) {
	var u Usage
	err := s.db.QueryRow(ctx, `SELECT
		coalesce(sum(ceil(extract(epoch FROM coalesce(ended_at,now())-running_at)/60)) FILTER (WHERE running_at IS NOT NULL),0)::bigint,
		coalesce(sum(proxy_bytes),0)::bigint FROM sessions WHERE project_id=$1`, project).Scan(&u.BrowserMinutes, &u.ProxyBytes)
	return u, err
}

// MetadataMatch selects sessions whose userMetadata value at Path equals Value.
type MetadataMatch struct {
	Path  []string
	Value json.RawMessage
}

// Query lists a project's sessions by status and metadata matches.
func (s *Store) Query(ctx context.Context, project, status string, matches []MetadataMatch) ([]Session, error) {
	where := "project_id=$1 AND ($2='' OR status=$2)"
	args := []any{project, status}
	for _, m := range matches {
		args = append(args, m.Path, string(m.Value))
		where += " AND metadata #> $" + strconv.Itoa(len(args)-1) + "::text[] = $" + strconv.Itoa(len(args)) + "::jsonb"
	}
	return s.querySessions(ctx, where, args...)
}

// SetUsage records a live or just-ended session's cumulative bandwidth:
// upstream proxy bytes, every egress byte, and the diet's counters (JSON,
// nil to keep the stored value). Byte counters only grow.
func (s *Store) SetUsage(ctx context.Context, session string, proxy, egress int64, diet []byte) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// The agent reports running totals; the ledger gets what each report
		// adds. A total lower than the stored one (an agent that restarted)
		// adds nothing, and the stored totals never go down, so no byte is
		// metered twice.
		var project string
		var oldProxy, oldSaved int64
		err := tx.QueryRow(ctx, `SELECT project_id, proxy_bytes, coalesce((diet_stats->>'abortedBytes')::bigint, 0)
			FROM sessions WHERE id=$1 FOR UPDATE`, session).Scan(&project, &oldProxy, &oldSaved)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var saved int64
		if diet != nil {
			var d struct {
				AbortedBytes int64 `json:"abortedBytes"`
			}
			if json.Unmarshal(diet, &d) != nil {
				return errors.New("invalid diet stats")
			}
			saved = d.AbortedBytes
			if saved < oldSaved {
				diet, saved = nil, oldSaved
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE sessions SET proxy_bytes=greatest(proxy_bytes,$2), egress_bytes=greatest(egress_bytes,$3),
			diet_stats=coalesce($4::jsonb, diet_stats) WHERE id=$1`, session, proxy, egress, diet); err != nil {
			return err
		}
		for _, d := range []struct {
			kind string
			n    int64
		}{{UsageProxyUpstream, proxy - oldProxy}, {UsageDietSaved, saved - oldSaved}} {
			if d.n <= 0 || (d.kind == UsageDietSaved && diet == nil) {
				continue
			}
			if _, err := tx.Exec(ctx, "INSERT INTO usage_events(session_id,project_id,kind,quantity) VALUES($1,$2,$3,$4)", session, project, d.kind, d.n); err != nil {
				return err
			}
		}
		return nil
	})
}

// Bandwidth is a session's bandwidth as its agent last reported it.
type Bandwidth struct {
	EgressBytes int64           `json:"egressBytes"`
	ProxyBytes  int64           `json:"proxyBytes"`
	Diet        json.RawMessage `json:"diet"`
}

// SessionBandwidth reads what SetUsage stored.
func (s *Store) SessionBandwidth(ctx context.Context, session string) (Bandwidth, error) {
	var b Bandwidth
	var diet []byte
	err := s.db.QueryRow(ctx, "SELECT egress_bytes, proxy_bytes, diet_stats FROM sessions WHERE id=$1", session).Scan(&b.EgressBytes, &b.ProxyBytes, &diet)
	if diet != nil {
		b.Diet = diet
	}
	return b, err
}
