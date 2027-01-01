// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/contract"
)

// ObserveOptions are a session's opt-in observability settings.
type ObserveOptions struct {
	// ResourceMapID and ResourceMapMode pin the session's network to a stored
	// map (strict or passthrough); mode record with no ID captures a new one.
	ResourceMapID   string `json:"resourceMapId,omitempty"`
	ResourceMapMode string `json:"resourceMapMode,omitempty"`
	WireTiming      bool   `json:"wireTiming,omitempty"`
	Stats           bool   `json:"stats,omitempty"`
	// KeepCredentials keeps cookies and Authorization headers in what a
	// record-mode session captures (browserSettings.resourceMap.keepCredentials).
	KeepCredentials bool `json:"keepCredentials,omitempty"`
	// SafeActions holds state-changing requests for a decision
	// (browserSettings.safeActions), validated; nil when off.
	SafeActions *contract.SafeActions `json:"safeActions,omitempty"`
	// Stealth presents the session as the person's own Chrome
	// (docs/stealth.md), resolved at create; nil when off.
	Stealth *StealthOptions `json:"stealth,omitempty"`
	// HumanInput paces the MCP tools' typing, clicks and scrolls like a
	// person's (browserSettings.humanInput).
	HumanInput bool `json:"humanInput,omitempty"`
	// InstantInput is an explicit humanInput false: a stealth session then
	// sends its input at once too, not briskly paced.
	InstantInput bool `json:"instantInput,omitempty"`
	// Passkeys runs the passkey relay (browserSettings.passkeys,
	// docs/passkeys.md).
	Passkeys bool `json:"passkeys,omitempty"`
	// Privacy is the session's privacy setting, the stricter of the
	// project's and browserSettings.privacy (package privacy).
	Privacy string `json:"privacy,omitempty"`
}

// ResourceMap is a stored map's metadata; its archive is the blob.
type ResourceMap struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"-"`
	CreatedAt time.Time `json:"createdAt"`
	Name      string    `json:"name,omitempty"`
	Source    string    `json:"source"`
	Entries   int       `json:"entries"`
	Bytes     int64     `json:"bytes"`
	BlobID    string    `json:"-"`
}

const resourceMapCols = "id,project_id,created_at,name,source,entries,bytes,blob_id"

func resourceMap(row pgx.Row) (ResourceMap, error) {
	var m ResourceMap
	err := row.Scan(&m.ID, &m.ProjectID, &m.CreatedAt, &m.Name, &m.Source, &m.Entries, &m.Bytes, &m.BlobID)
	return m, missing(err)
}

// The project resource map quotas (OPENBASE_RESOURCE_MAP_PROJECT_MAX_COUNT
// and _MAX_BYTES).
var (
	ErrMapCount = errors.New("the project has its maximum number of resource maps")
	ErrMapBytes = errors.New("the project's resource maps would exceed their byte quota")
)

// CheckMapQuota tells whether a project holding count maps of total bytes
// may add one of size bytes.
func CheckMapQuota(count int, total, size int64, maxCount int, maxBytes int64) error {
	switch {
	case count >= maxCount:
		return ErrMapCount
	case total+size > maxBytes:
		return ErrMapBytes
	}
	return nil
}

// ResourceMapUsage returns how many maps a project holds and their bytes.
func (s *Store) ResourceMapUsage(ctx context.Context, project string) (count int, total int64, err error) {
	err = s.db.QueryRow(ctx, "SELECT count(*), coalesce(sum(bytes),0) FROM resource_maps WHERE project_id=$1", project).Scan(&count, &total)
	return count, total, err
}

// AddResourceMap stores a map's metadata if the project stays within its
// quotas. The project row is locked, so concurrent uploads cannot both pass.
func (s *Store) AddResourceMap(ctx context.Context, m ResourceMap, maxCount int, maxBytes int64) (ResourceMap, error) {
	var out ResourceMap
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT 1 FROM projects WHERE id=$1 FOR UPDATE", m.ProjectID); err != nil {
			return err
		}
		var count int
		var total int64
		if err := tx.QueryRow(ctx, "SELECT count(*), coalesce(sum(bytes),0) FROM resource_maps WHERE project_id=$1", m.ProjectID).Scan(&count, &total); err != nil {
			return err
		}
		if err := CheckMapQuota(count, total, m.Bytes, maxCount, maxBytes); err != nil {
			return err
		}
		var err error
		out, err = resourceMap(tx.QueryRow(ctx, "INSERT INTO resource_maps(project_id,name,source,entries,bytes,blob_id) VALUES($1,$2,$3,$4,$5,$6) RETURNING "+resourceMapCols,
			m.ProjectID, m.Name, m.Source, m.Entries, m.Bytes, m.BlobID))
		return err
	})
	return out, err
}

// ExpireResourceMaps removes maps recorded from sessions (source "session")
// created before cutoff, and returns their blobs. Uploaded maps are kept
// until deleted.
func (s *Store) ExpireResourceMaps(ctx context.Context, cutoff time.Time, limit int) ([]string, error) {
	rows, err := s.db.Query(ctx, `DELETE FROM resource_maps WHERE id IN (
		SELECT id FROM resource_maps WHERE source='session' AND created_at < $1 ORDER BY created_at LIMIT $2) RETURNING blob_id`, cutoff, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ResourceMap returns one of a project's maps.
func (s *Store) ResourceMap(ctx context.Context, project, id string) (ResourceMap, error) {
	return resourceMap(s.db.QueryRow(ctx, "SELECT "+resourceMapCols+" FROM resource_maps WHERE project_id=$1 AND id=$2", project, id))
}

// ResourceMaps lists a project's maps, newest first.
func (s *Store) ResourceMaps(ctx context.Context, project string, limit int) ([]ResourceMap, error) {
	rows, err := s.db.Query(ctx, "SELECT "+resourceMapCols+" FROM resource_maps WHERE project_id=$1 ORDER BY created_at DESC, id LIMIT $2", project, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ResourceMap, error) { return resourceMap(row) })
}

// DeleteResourceMap removes a map and returns its blob. A session that
// already loaded the map keeps its copy.
func (s *Store) DeleteResourceMap(ctx context.Context, project, id string) (string, error) {
	var blob string
	err := s.db.QueryRow(ctx, "DELETE FROM resource_maps WHERE project_id=$1 AND id=$2 RETURNING blob_id", project, id).Scan(&blob)
	return blob, missing(err)
}

// CrashReport is a stored crash report. It never holds page content, URLs,
// cookies or CDP parameters: only what CrashContext carries, the sandbox
// image and how the session ended.
type CrashReport struct {
	ID        string    `json:"id"`
	SessionID string    `json:"sessionId"`
	CreatedAt time.Time `json:"createdAt"`
	contract.CrashContext
	Image  string `json:"image,omitempty"`
	Ending string `json:"ending,omitempty"`
}

func crashReport(row pgx.Row) (CrashReport, error) {
	var c CrashReport
	var raw []byte
	if err := row.Scan(&c.ID, &c.SessionID, &c.CreatedAt, &raw); err != nil {
		return c, missing(err)
	}
	var body CrashReport
	if err := json.Unmarshal(raw, &body); err != nil {
		return c, err
	}
	body.ID, body.SessionID, body.CreatedAt = c.ID, c.SessionID, c.CreatedAt
	return body, nil
}

// AddCrashReport stores a report, points the session at it and keeps only
// the newest keep reports of the project.
func (s *Store) AddCrashReport(ctx context.Context, project, session string, c CrashReport, keep int) (CrashReport, error) {
	c.ID, c.SessionID = "", ""
	body, err := json.Marshal(c)
	if err != nil {
		return c, err
	}
	var out CrashReport
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var e error
		out, e = crashReport(tx.QueryRow(ctx, "INSERT INTO crash_reports(project_id,session_id,report) VALUES($1,$2,$3) RETURNING id,session_id,created_at,report", project, session, body))
		if e != nil {
			return e
		}
		if _, e = tx.Exec(ctx, "UPDATE sessions SET crash_report_id=$2 WHERE id=$1", session, out.ID); e != nil {
			return e
		}
		// Sessions whose report is trimmed stop pointing at it.
		_, e = tx.Exec(ctx, `WITH gone AS (DELETE FROM crash_reports WHERE project_id=$1 AND id NOT IN (
			SELECT id FROM crash_reports WHERE project_id=$1 ORDER BY created_at DESC, id DESC LIMIT $2) RETURNING id)
			UPDATE sessions SET crash_report_id=NULL WHERE crash_report_id IN (SELECT id FROM gone)`, project, max(keep, 1))
		return e
	})
	return out, err
}

// UpdateCrashReport replaces a stored report's body.
func (s *Store) UpdateCrashReport(ctx context.Context, c CrashReport) error {
	id := c.ID
	c.ID, c.SessionID = "", ""
	body, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, "UPDATE crash_reports SET report=$2 WHERE id=$1", id, body)
	return err
}

// CrashReport returns one of a project's reports.
func (s *Store) CrashReport(ctx context.Context, project, id string) (CrashReport, error) {
	return crashReport(s.db.QueryRow(ctx, "SELECT id,session_id,created_at,report FROM crash_reports WHERE project_id=$1 AND id=$2", project, id))
}

// CrashReports lists a project's reports newest first, optionally for one session.
func (s *Store) CrashReports(ctx context.Context, project, session string, limit int) ([]CrashReport, error) {
	rows, err := s.db.Query(ctx, `SELECT id,session_id,created_at,report FROM crash_reports
		WHERE project_id=$1 AND ($2='' OR session_id=$2) ORDER BY created_at DESC, id DESC LIMIT $3`, project, session, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (CrashReport, error) { return crashReport(row) })
}

// SessionCrash returns the newest report of a session.
func (s *Store) SessionCrash(ctx context.Context, session string) (CrashReport, error) {
	return crashReport(s.db.QueryRow(ctx, "SELECT id,session_id,created_at,report FROM crash_reports WHERE session_id=$1 ORDER BY created_at DESC, id DESC LIMIT 1", session))
}

// RecentMethods returns the method names of a session's last n journaled
// CDP commands, oldest first. Names only.
func (s *Store) RecentMethods(ctx context.Context, session string, n int) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT m FROM (SELECT seq, entry->>'method' AS m FROM cdp_logs
		WHERE session_id=$1 AND entry ? 'request' ORDER BY seq DESC LIMIT $2) t WHERE m IS NOT NULL ORDER BY seq`, session, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// JournalCommand is one answered command from the gateway's CDP journal.
type JournalCommand struct {
	Method                string
	RequestAt, ResponseAt time.Time
}

// JournalCommands returns a session's answered CDP commands in order.
func (s *Store) JournalCommands(ctx context.Context, session string) ([]JournalCommand, error) {
	rows, err := s.db.Query(ctx, `SELECT entry->>'method', (entry->'request'->>'timestamp')::bigint, (entry->'response'->>'timestamp')::bigint
		FROM cdp_logs WHERE session_id=$1 AND entry ? 'request' AND entry ? 'response' ORDER BY seq`, session)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (JournalCommand, error) {
		var c JournalCommand
		var method *string
		var req, resp *int64
		if err := row.Scan(&method, &req, &resp); err != nil {
			return c, err
		}
		if method != nil {
			c.Method = *method
		}
		if req != nil {
			c.RequestAt = time.UnixMilli(*req)
		}
		if resp != nil {
			c.ResponseAt = time.UnixMilli(*resp)
		}
		return c, nil
	})
}
