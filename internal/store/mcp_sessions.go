// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"time"
)

// MCPSession is the state of one MCP connection, shared by every replica:
// the client and who it acts as, the sessions it owns, the current OpenBase
// session and the eval run.
type MCPSession struct {
	ID, ProjectID, Client string
	// Key is the API key id the connection started with; Label its owner
	// label (mcp.ClientHeader), settled by its first tool call (Labelled).
	Key, Label string
	Labelled   bool
	// Owned are the sessions the connection created or chose to use.
	Owned []string
	// Started are the sessions it created, released when it ends.
	Started []string
	// Session is the current OpenBase session; Run the active eval run.
	Session, Run string
	Screenshots  bool
	// Capture says the run records its calls for compile with their values
	// (run_start compile:true); it resets when the run changes.
	Capture bool
	// Apps says the client draws MCP Apps views (set at initialize).
	Apps bool
	// Version increases with every change.
	Version int64
}

const mcpSessionCols = "id,project_id,client,key_id,label,labelled,owned,current_session,run_id,screenshots,capture,version,started,apps"

func scanMCPSession(row interface{ Scan(...any) error }) (MCPSession, error) {
	var m MCPSession
	err := row.Scan(&m.ID, &m.ProjectID, &m.Client, &m.Key, &m.Label, &m.Labelled, &m.Owned, &m.Session, &m.Run, &m.Screenshots, &m.Capture, &m.Version, &m.Started, &m.Apps)
	return m, missing(err)
}

// CreateMCPSession stores a new MCP connection's state: m's ID, ProjectID,
// Client, Key, Label and Apps.
func (s *Store) CreateMCPSession(ctx context.Context, m MCPSession) (MCPSession, error) {
	return scanMCPSession(s.db.QueryRow(ctx, "INSERT INTO mcp_sessions(id,project_id,client,key_id,label,apps) VALUES($1,$2,$3,$4,$5,$6) RETURNING "+mcpSessionCols, m.ID, m.ProjectID, m.Client, m.Key, m.Label, m.Apps))
}

// LabelMCPSession settles the connection's owner label on its first tool
// call: label when not empty, else the one it was created with. Once settled
// it stays; the stored state is returned either way.
func (s *Store) LabelMCPSession(ctx context.Context, id, label string) (MCPSession, error) {
	return scanMCPSession(s.db.QueryRow(ctx, `UPDATE mcp_sessions SET label=CASE WHEN labelled OR $2='' THEN label ELSE $2 END,
		version=version+(NOT labelled)::int, labelled=true WHERE id=$1 RETURNING `+mcpSessionCols, id, label))
}

// TouchMCPSession returns the project's MCP connection state and records the
// request; contract.ErrNotFound when it has ended or expired.
func (s *Store) TouchMCPSession(ctx context.Context, project, id string) (MCPSession, error) {
	return scanMCPSession(s.db.QueryRow(ctx, "UPDATE mcp_sessions SET last_seen_at=now() WHERE id=$1 AND project_id=$2 RETURNING "+mcpSessionCols, id, project))
}

// SetMCPCurrent makes session the connection's current OpenBase session and
// adds it to the sessions the connection owns.
func (s *Store) SetMCPCurrent(ctx context.Context, id, session string) (int64, error) {
	return s.mcpUpdate(ctx, "current_session=$2::text,owned=CASE WHEN $2::text=ANY(owned) THEN owned ELSE array_append(owned,$2::text) END", id, session)
}

// AddMCPStarted records a session the connection created, so that ending
// the connection releases it. The cached copy has no use for it, so the
// version stays.
func (s *Store) AddMCPStarted(ctx context.Context, id, session string) error {
	_, err := s.db.Exec(ctx, "UPDATE mcp_sessions SET started=array_append(started,$2::text) WHERE id=$1 AND NOT $2::text=ANY(started)", id, session)
	return err
}

// SetMCPRun replaces the connection's run and screenshot setting (run_start).
func (s *Store) SetMCPRun(ctx context.Context, id, run string, screenshots, capture bool) (int64, error) {
	return s.mcpUpdate(ctx, "run_id=$2,screenshots=$3,capture=$4", id, run, screenshots, capture)
}

// ClaimMCPRun sets the connection's run to run if it has none and returns the
// run it then has: run, or one another request set first.
func (s *Store) ClaimMCPRun(ctx context.Context, id, run string) (MCPSession, error) {
	return scanMCPSession(s.db.QueryRow(ctx, `UPDATE mcp_sessions SET run_id=CASE WHEN run_id='' THEN $2 ELSE run_id END,
		capture=CASE WHEN run_id='' THEN false ELSE capture END,
		version=version+(run_id='')::int WHERE id=$1 RETURNING `+mcpSessionCols, id, run))
}

// ClearMCPRun drops the connection's run if it is still run.
func (s *Store) ClearMCPRun(ctx context.Context, id, run string) (int64, error) {
	return s.mcpUpdate(ctx, "capture=CASE WHEN run_id=$2 THEN false ELSE capture END,run_id=CASE WHEN run_id=$2 THEN '' ELSE run_id END", id, run)
}

func (s *Store) mcpUpdate(ctx context.Context, set, id string, args ...any) (int64, error) {
	var v int64
	err := s.db.QueryRow(ctx, "UPDATE mcp_sessions SET "+set+",version=version+1 WHERE id=$1 RETURNING version", append([]any{id}, args...)...).Scan(&v)
	return v, missing(err)
}

// EndMCPSession removes the project's MCP connection and returns its state,
// whose run the caller ends.
func (s *Store) EndMCPSession(ctx context.Context, project, id string) (MCPSession, error) {
	return scanMCPSession(s.db.QueryRow(ctx, "DELETE FROM mcp_sessions WHERE id=$1 AND project_id=$2 RETURNING "+mcpSessionCols, id, project))
}

// ExpireMCPSessions removes MCP connections idle since before and returns
// them, so the caller ends their runs. Each row is returned to one caller.
func (s *Store) ExpireMCPSessions(ctx context.Context, before time.Time) ([]MCPSession, error) {
	rows, err := s.db.Query(ctx, "DELETE FROM mcp_sessions WHERE last_seen_at<$1 RETURNING "+mcpSessionCols, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPSession
	for rows.Next() {
		m, err := scanMCPSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
