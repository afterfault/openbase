// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/contract"
)

// ErrRunEnded rejects a step on, or a second end of, a run that already ended.
var ErrRunEnded = errors.New("run has already ended")

// ErrInvalidCursor rejects a run list cursor that names no run of the project.
var ErrInvalidCursor = errors.New("invalid cursor")

// Run statuses. Every status but RunRunning is final.
const (
	RunRunning   = "running"
	RunCompleted = "completed"
	RunPassed    = "passed"
	RunFailed    = "failed"
	RunError     = "error"
	RunAborted   = "aborted"
)

// Cost is what a run spent, as reported by the agent.
type Cost struct {
	USD          *float64 `json:"usd,omitempty"`
	InputTokens  *int64   `json:"inputTokens,omitempty"`
	OutputTokens *int64   `json:"outputTokens,omitempty"`
}

// Run is one agent or eval attempt at a task, optionally attached to a
// browser session.
type Run struct {
	ID        string          `json:"id"`
	ProjectID string          `json:"projectId"`
	SessionID string          `json:"sessionId,omitempty"`
	Source    string          `json:"source"`
	Task      string          `json:"task"`
	Model     string          `json:"model"`
	Status    string          `json:"status"`
	Outcome   string          `json:"outcome,omitempty"`
	Score     *float64        `json:"score,omitempty"`
	Cost      *Cost           `json:"cost,omitempty"`
	Metadata  json.RawMessage `json:"metadata,omitempty"`
	StepCount int             `json:"stepCount"`
	StartedAt time.Time       `json:"startedAt"`
	EndedAt   *time.Time      `json:"endedAt,omitempty"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

// Step is one action of a run: a tool call, a CDP command or a note.
type Step struct {
	RunID        string          `json:"runId"`
	Seq          int             `json:"seq"`
	Kind         string          `json:"kind"`
	Name         string          `json:"name"`
	SessionID    string          `json:"sessionId,omitempty"`
	Input        json.RawMessage `json:"input,omitempty"`
	Output       json.RawMessage `json:"output,omitempty"`
	Error        string          `json:"error,omitempty"`
	StartedAt    time.Time       `json:"startedAt"`
	DurationMs   int64           `json:"durationMs"`
	ScreenshotID string          `json:"screenshotId,omitempty"`
}

// Verdict is an external grader's judgement of a run.
type Verdict struct {
	ID        string          `json:"id"`
	RunID     string          `json:"runId"`
	Grader    string          `json:"grader,omitempty"`
	Passed    *bool           `json:"passed,omitempty"`
	Score     *float64        `json:"score,omitempty"`
	Reason    string          `json:"reason,omitempty"`
	Details   json.RawMessage `json:"details,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
}

// RunFilter selects runs; empty fields do not filter. Cursor is the ID of the
// last run of the previous page.
type RunFilter struct {
	SessionID, Status, Cursor string
	Limit                     int
}

// RunUpdate changes the fields that are set. A Status other than "running"
// ends the run. Metadata replaces the whole object; Cost replaces all of the
// cost; an empty SessionID detaches the run from its session.
type RunUpdate struct {
	Status, Outcome *string
	Score           *float64
	Cost            *Cost
	Metadata        json.RawMessage
	SessionID       *string
}

const runCols = "id,project_id,coalesce(session_id,''),source,task,model,status,outcome,score,cost_usd,input_tokens,output_tokens," +
	"coalesce(metadata::text,''),step_count,started_at,ended_at,updated_at"

func scanRun(row pgx.Row) (Run, error) {
	var r Run
	var c Cost
	var meta string
	err := row.Scan(&r.ID, &r.ProjectID, &r.SessionID, &r.Source, &r.Task, &r.Model, &r.Status, &r.Outcome, &r.Score,
		&c.USD, &c.InputTokens, &c.OutputTokens, &meta, &r.StepCount, &r.StartedAt, &r.EndedAt, &r.UpdatedAt)
	if c.USD != nil || c.InputTokens != nil || c.OutputTokens != nil {
		r.Cost = &c
	}
	if meta != "" {
		r.Metadata = json.RawMessage(meta)
	}
	return r, missing(err)
}

const stepCols = "run_id,seq,kind,name,coalesce(session_id,''),coalesce(input::text,''),coalesce(output::text,''),error,started_at,duration_ms,coalesce(screenshot_id,'')"

func scanStep(row pgx.Row) (Step, error) {
	var st Step
	var in, out string
	err := row.Scan(&st.RunID, &st.Seq, &st.Kind, &st.Name, &st.SessionID, &in, &out, &st.Error, &st.StartedAt, &st.DurationMs, &st.ScreenshotID)
	st.Input, st.Output = raw(in), raw(out)
	return st, missing(err)
}

const verdictCols = "id,run_id,grader,passed,score,reason,coalesce(details::text,''),created_at"

func scanVerdict(row pgx.Row) (Verdict, error) {
	var v Verdict
	var details string
	err := row.Scan(&v.ID, &v.RunID, &v.Grader, &v.Passed, &v.Score, &v.Reason, &details, &v.CreatedAt)
	v.Details = raw(details)
	return v, missing(err)
}

func raw(s string) json.RawMessage {
	if s == "" {
		return nil
	}
	return json.RawMessage(s)
}

// jsonText passes JSON to a ::text::json(b) parameter; empty becomes NULL.
func jsonText(b json.RawMessage) *string {
	if len(b) == 0 {
		return nil
	}
	s := string(b)
	return &s
}

func nullText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func costCols(c *Cost) (*float64, *int64, *int64) {
	if c == nil {
		return nil, nil, nil
	}
	return c.USD, c.InputTokens, c.OutputTokens
}

// CreateRun starts a run. The ID and start time are assigned here and the
// status is always "running"; an empty Source means "api".
func (s *Store) CreateRun(ctx context.Context, r Run) (Run, error) {
	if r.Source == "" {
		r.Source = "api"
	}
	usd, in, out := costCols(r.Cost)
	return scanRun(s.db.QueryRow(ctx, `INSERT INTO runs(project_id,session_id,source,task,model,metadata,cost_usd,input_tokens,output_tokens)
		VALUES($1,$2,$3,$4,$5,$6::text::jsonb,$7,$8,$9) RETURNING `+runCols,
		r.ProjectID, nullText(r.SessionID), r.Source, r.Task, r.Model, jsonText(r.Metadata), usd, in, out))
}

// Run returns a run of the project; runs of other projects are
// contract.ErrNotFound.
func (s *Store) Run(ctx context.Context, project, id string) (Run, error) {
	return scanRun(s.db.QueryRow(ctx, "SELECT "+runCols+" FROM runs WHERE project_id=$1 AND id=$2", project, id))
}

// LookupRun returns a run of any project, for callers that authenticated the
// run ID itself (a grader token).
func (s *Store) LookupRun(ctx context.Context, id string) (Run, error) {
	return scanRun(s.db.QueryRow(ctx, "SELECT "+runCols+" FROM runs WHERE id=$1", id))
}

// Runs lists runs newest first. The returned cursor is empty on the last page.
func (s *Store) Runs(ctx context.Context, project string, f RunFilter) ([]Run, string, error) {
	limit := f.Limit
	if limit < 1 || limit > 200 {
		limit = 50
	}
	where, args := "project_id=$1", []any{project}
	if f.SessionID != "" {
		args = append(args, f.SessionID)
		where += fmt.Sprintf(" AND session_id=$%d", len(args))
	}
	if f.Status != "" {
		args = append(args, f.Status)
		where += fmt.Sprintf(" AND status=$%d", len(args))
	}
	if f.Cursor != "" {
		var at time.Time
		err := s.db.QueryRow(ctx, "SELECT started_at FROM runs WHERE project_id=$1 AND id=$2", project, f.Cursor).Scan(&at)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", ErrInvalidCursor
		}
		if err != nil {
			return nil, "", err
		}
		args = append(args, at, f.Cursor)
		where += fmt.Sprintf(" AND (started_at,id) < ($%d,$%d)", len(args)-1, len(args))
	}
	args = append(args, limit+1)
	rows, err := s.db.Query(ctx, "SELECT "+runCols+" FROM runs WHERE "+where+
		fmt.Sprintf(" ORDER BY started_at DESC,id DESC LIMIT $%d", len(args)), args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	list := []Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, "", err
		}
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(list) > limit {
		list = list[:limit]
		next = list[limit-1].ID
	}
	return list, next, nil
}

// UpdateRun applies u. Setting a final status ends the run once; changing the
// status of an ended run is ErrRunEnded. Other fields stay writable after the
// run ended, so late cost or scores can still be recorded.
func (s *Store) UpdateRun(ctx context.Context, project, id string, u RunUpdate) (Run, error) {
	var out Run
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, "SELECT status FROM runs WHERE project_id=$1 AND id=$2 FOR UPDATE", project, id).Scan(&status)
		if err != nil {
			return missing(err)
		}
		if u.Status != nil && status != RunRunning {
			return ErrRunEnded
		}
		usd, in, outTokens := costCols(u.Cost)
		var session *string
		if u.SessionID != nil {
			session = nullText(*u.SessionID)
		}
		out, err = scanRun(tx.QueryRow(ctx, `UPDATE runs SET
			status=coalesce($3,status),
			ended_at=CASE WHEN $3::text IS NOT NULL AND $3::text<>'running' THEN clock_timestamp() ELSE ended_at END,
			outcome=coalesce($4,outcome),
			score=CASE WHEN $5::boolean THEN $6 ELSE score END,
			cost_usd=CASE WHEN $7::boolean THEN $8 ELSE cost_usd END,
			input_tokens=CASE WHEN $7::boolean THEN $9 ELSE input_tokens END,
			output_tokens=CASE WHEN $7::boolean THEN $10 ELSE output_tokens END,
			metadata=CASE WHEN $11::text IS NOT NULL THEN $11::text::jsonb ELSE metadata END,
			session_id=CASE WHEN $12::boolean THEN $13 ELSE session_id END,
			updated_at=clock_timestamp()
			WHERE project_id=$1 AND id=$2 RETURNING `+runCols,
			project, id, u.Status, u.Outcome, u.Score != nil, u.Score, u.Cost != nil, usd, in, outTokens,
			jsonText(u.Metadata), u.SessionID != nil, session))
		return err
	})
	if err == nil && u.Status != nil && *u.Status != RunRunning && s.runEnded != nil {
		s.runEnded(ctx, out)
	}
	return out, err
}

// AbandonRuns ends running runs of a source that have had no activity since
// idleSince: their client went away without ending them. They become
// "aborted" with an "abandoned" outcome. It returns how many it ended.
func (s *Store) AbandonRuns(ctx context.Context, source string, idleSince time.Time) (int64, error) {
	rows, err := s.db.Query(ctx, `UPDATE runs SET status='aborted', ended_at=clock_timestamp(), updated_at=clock_timestamp(),
		outcome=CASE WHEN outcome='' THEN 'abandoned: no activity' ELSE outcome END
		WHERE source=$1 AND status='running' AND updated_at<$2 RETURNING `+runCols, source, idleSince)
	if err != nil {
		return 0, err
	}
	ended, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Run, error) { return scanRun(row) })
	if err != nil {
		return 0, err
	}
	if s.runEnded != nil {
		for _, r := range ended {
			s.runEnded(ctx, r)
		}
	}
	return int64(len(ended)), nil
}

// AddStep appends a step and assigns its sequence number atomically. A step
// without a session inherits the run's; a zero StartedAt means now.
func (s *Store) AddStep(ctx context.Context, project, runID string, st Step) (Step, error) {
	var started *time.Time
	if !st.StartedAt.IsZero() {
		started = &st.StartedAt
	}
	out, err := scanStep(s.db.QueryRow(ctx, `WITH r AS (
			UPDATE runs SET step_count=step_count+1, updated_at=clock_timestamp()
			WHERE project_id=$1 AND id=$2 AND status='running' RETURNING step_count, session_id)
		INSERT INTO run_steps(run_id,seq,kind,name,session_id,input,output,error,started_at,duration_ms,screenshot_id)
		SELECT $2, r.step_count, $3, $4, coalesce($5, r.session_id), $6::text::json, $7::text::json, $8,
			coalesce($9, clock_timestamp()), $10, $11 FROM r
		RETURNING `+stepCols,
		project, runID, st.Kind, st.Name, nullText(st.SessionID), jsonText(st.Input), jsonText(st.Output), st.Error,
		started, st.DurationMs, nullText(st.ScreenshotID)))
	if errors.Is(err, contract.ErrNotFound) {
		if _, err := s.Run(ctx, project, runID); err != nil {
			return Step{}, err
		}
		return Step{}, ErrRunEnded
	}
	return out, err
}

// Steps returns up to limit steps with seq greater than after, in order.
func (s *Store) Steps(ctx context.Context, project, runID string, after, limit int) ([]Step, error) {
	if limit < 1 || limit > 1000 {
		limit = 100
	}
	if _, err := s.Run(ctx, project, runID); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, "SELECT "+stepCols+" FROM run_steps WHERE run_id=$1 AND seq>$2 ORDER BY seq LIMIT $3", runID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Step{}
	for rows.Next() {
		st, err := scanStep(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, st)
	}
	return list, rows.Err()
}

// AddVerdict records a grader's verdict, before or after the run ended.
func (s *Store) AddVerdict(ctx context.Context, project, runID string, v Verdict) (Verdict, error) {
	return scanVerdict(s.db.QueryRow(ctx, `INSERT INTO run_verdicts(run_id,grader,passed,score,reason,details)
		SELECT id,$3,$4,$5,$6,$7::text::json FROM runs WHERE project_id=$1 AND id=$2 RETURNING `+verdictCols,
		project, runID, v.Grader, v.Passed, v.Score, v.Reason, jsonText(v.Details)))
}

// Verdicts lists a run's verdicts, oldest first.
func (s *Store) Verdicts(ctx context.Context, project, runID string) ([]Verdict, error) {
	if _, err := s.Run(ctx, project, runID); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, "SELECT "+verdictCols+" FROM run_verdicts WHERE run_id=$1 ORDER BY created_at,id", runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Verdict{}
	for rows.Next() {
		v, err := scanVerdict(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return list, rows.Err()
}
