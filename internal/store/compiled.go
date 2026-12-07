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

// CompiledFunction is a recorded run compiled into a program
// (internal/compile); Latest is its newest version.
type CompiledFunction struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"projectId"`
	Name      string    `json:"name"`
	Origin    string    `json:"origin"`
	SourceRun string    `json:"sourceRun"`
	Latest    int       `json:"latest"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// CompiledVersion is one version of a compiled function's manifest.
type CompiledVersion struct {
	FunctionID string          `json:"functionId"`
	Version    int             `json:"version"`
	Manifest   json.RawMessage `json:"manifest"`
	Hash       string          `json:"hash"`
	Reason     string          `json:"reason,omitempty"`
	// Candidate is a repair kept for review: runs use it only when asked
	// for by number, until PromoteCompiledCandidate makes it the latest.
	// Base is the version it repaired.
	Candidate bool      `json:"candidate,omitempty"`
	Base      int       `json:"base,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// Compiled run states.
const (
	CompiledRunning   = "running"
	CompiledPaused    = "paused"
	CompiledSucceeded = "succeeded"
	CompiledFailed    = "failed"
)

// CompiledRun is one run of a compiled function. Need says what a paused
// run waits for; Answer is the repair a caller sent.
type CompiledRun struct {
	ID         string          `json:"id"`
	ProjectID  string          `json:"projectId"`
	FunctionID string          `json:"functionId"`
	Version    int             `json:"version"`
	SessionID  string          `json:"sessionId,omitempty"`
	Status     string          `json:"status"`
	Step       string          `json:"step,omitempty"`
	Need       json.RawMessage `json:"need,omitempty"`
	Answer     json.RawMessage `json:"answer,omitempty"`
	Output     json.RawMessage `json:"output,omitempty"`
	Error      string          `json:"error,omitempty"`
	Promoted   int             `json:"promoted,omitempty"`
	// Candidate is the version a repair by the server's repair command
	// was kept as, for review before it is promoted.
	Candidate  int             `json:"candidate,omitempty"`
	Steps      json.RawMessage `json:"steps,omitempty"`
	StartedAt  time.Time       `json:"startedAt"`
	UpdatedAt  time.Time       `json:"updatedAt"`
	FinishedAt *time.Time      `json:"finishedAt,omitempty"`
}

const compiledFnCols = "id,project_id,name,origin,source_run,latest,created_at,updated_at"

func scanCompiledFn(row pgx.Row) (CompiledFunction, error) {
	var f CompiledFunction
	err := row.Scan(&f.ID, &f.ProjectID, &f.Name, &f.Origin, &f.SourceRun, &f.Latest, &f.CreatedAt, &f.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, contract.ErrNotFound
	}
	return f, err
}

// ErrCompiledExists is returned when a project already has a compiled
// function of that name.
var ErrCompiledExists = errors.New("a compiled function with this name exists")

// ErrCompiledMoved is returned when a version is promoted from one that is
// no longer the latest.
var ErrCompiledMoved = errors.New("the compiled function has a newer version")

// CreateCompiled stores a new compiled function with its first version.
func (s *Store) CreateCompiled(ctx context.Context, f CompiledFunction, manifest json.RawMessage, hash string) (CompiledFunction, error) {
	var out CompiledFunction
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		out, err = scanCompiledFn(tx.QueryRow(ctx, `INSERT INTO compiled_functions(project_id,name,origin,source_run)
			VALUES($1,$2,$3,$4) ON CONFLICT (project_id,name) DO NOTHING RETURNING `+compiledFnCols, f.ProjectID, f.Name, f.Origin, f.SourceRun))
		if errors.Is(err, contract.ErrNotFound) {
			return ErrCompiledExists
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO compiled_versions(function_id,version,manifest,hash,reason) VALUES($1,1,$2::text::jsonb,$3,'compiled')",
			out.ID, string(manifest), hash)
		return err
	})
	return out, err
}

// CompiledFn returns a project's compiled function by id or name.
func (s *Store) CompiledFn(ctx context.Context, project, idOrName string) (CompiledFunction, error) {
	return scanCompiledFn(s.db.QueryRow(ctx, "SELECT "+compiledFnCols+" FROM compiled_functions WHERE project_id=$1 AND (id=$2 OR name=$2)", project, idOrName))
}

// CompiledFns lists a project's compiled functions, newest first, at most 500.
func (s *Store) CompiledFns(ctx context.Context, project string) ([]CompiledFunction, error) {
	rows, err := s.db.Query(ctx, "SELECT "+compiledFnCols+" FROM compiled_functions WHERE project_id=$1 ORDER BY created_at DESC LIMIT 500", project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CompiledFunction
	for rows.Next() {
		f, err := scanCompiledFn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// DeleteCompiled deletes a compiled function with its versions and runs.
func (s *Store) DeleteCompiled(ctx context.Context, project, id string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM compiled_functions WHERE project_id=$1 AND id=$2", project, id)
	if err == nil && tag.RowsAffected() == 0 {
		return contract.ErrNotFound
	}
	return err
}

// CompiledVersion returns one version of a project's compiled function;
// version 0 is the latest.
func (s *Store) CompiledVersion(ctx context.Context, project, fnID string, version int) (CompiledVersion, error) {
	var v CompiledVersion
	var manifest string
	err := s.db.QueryRow(ctx, `SELECT v.function_id,v.version,v.manifest::text,v.hash,v.reason,v.candidate,v.base,v.created_at
		FROM compiled_versions v JOIN compiled_functions f ON f.id=v.function_id
		WHERE f.project_id=$1 AND f.id=$2 AND v.version=CASE WHEN $3=0 THEN f.latest ELSE $3 END`, project, fnID, version).
		Scan(&v.FunctionID, &v.Version, &manifest, &v.Hash, &v.Reason, &v.Candidate, &v.Base, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, contract.ErrNotFound
	}
	v.Manifest = json.RawMessage(manifest)
	return v, err
}

// CompiledVersions lists a compiled function's versions, newest first,
// without their manifests.
func (s *Store) CompiledVersions(ctx context.Context, project, fnID string) ([]CompiledVersion, error) {
	rows, err := s.db.Query(ctx, `SELECT v.function_id,v.version,v.hash,v.reason,v.candidate,v.base,v.created_at
		FROM compiled_versions v JOIN compiled_functions f ON f.id=v.function_id
		WHERE f.project_id=$1 AND f.id=$2 ORDER BY v.version DESC LIMIT 200`, project, fnID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CompiledVersion
	for rows.Next() {
		var v CompiledVersion
		if err := rows.Scan(&v.FunctionID, &v.Version, &v.Hash, &v.Reason, &v.Candidate, &v.Base, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Build makes a version's manifest and hash once its number is known.
type Build func(version int) (manifest json.RawMessage, hash string, err error)

// PromoteCompiled adds a version repaired from version from and makes it
// the latest. It fails with ErrCompiledMoved when from is no longer the
// latest version.
func (s *Store) PromoteCompiled(ctx context.Context, project, fnID string, from int, build Build, reason string) (int, error) {
	return s.addCompiledVersion(ctx, project, fnID, from, build, reason, false)
}

// AddCompiledCandidate keeps a version repaired from version from as a
// candidate: the latest version does not change.
func (s *Store) AddCompiledCandidate(ctx context.Context, project, fnID string, from int, build Build, reason string) (int, error) {
	return s.addCompiledVersion(ctx, project, fnID, from, build, reason, true)
}

func (s *Store) addCompiledVersion(ctx context.Context, project, fnID string, from int, build Build, reason string, candidate bool) (int, error) {
	var version int
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var latest int
		err := tx.QueryRow(ctx, "SELECT latest FROM compiled_functions WHERE project_id=$1 AND id=$2 FOR UPDATE", project, fnID).Scan(&latest)
		if errors.Is(err, pgx.ErrNoRows) {
			return contract.ErrNotFound
		}
		if err != nil {
			return err
		}
		if !candidate && latest != from {
			return ErrCompiledMoved
		}
		if err := tx.QueryRow(ctx, "SELECT coalesce(max(version),0)+1 FROM compiled_versions WHERE function_id=$1", fnID).Scan(&version); err != nil {
			return err
		}
		manifest, hash, err := build(version)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO compiled_versions(function_id,version,manifest,hash,reason,candidate,base) VALUES($1,$2,$3::text::jsonb,$4,$5,$6,$7)",
			fnID, version, string(manifest), hash, reason, candidate, from); err != nil {
			return err
		}
		if !candidate {
			_, err = tx.Exec(ctx, "UPDATE compiled_functions SET latest=$2, updated_at=now() WHERE id=$1", fnID, version)
		}
		return err
	})
	return version, err
}

// ErrNotCandidate is a promotion of a version that is not a candidate.
var ErrNotCandidate = errors.New("the version is not a candidate: it was promoted already or is the compiled one")

// PromoteCompiledCandidate makes a candidate version the latest. It fails
// with ErrCompiledMoved when the version it repaired is no longer the
// latest (another repair was promoted first).
func (s *Store) PromoteCompiledCandidate(ctx context.Context, project, fnID string, version int) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var latest int
		err := tx.QueryRow(ctx, "SELECT latest FROM compiled_functions WHERE project_id=$1 AND id=$2 FOR UPDATE", project, fnID).Scan(&latest)
		if errors.Is(err, pgx.ErrNoRows) {
			return contract.ErrNotFound
		}
		if err != nil {
			return err
		}
		var candidate bool
		var base int
		err = tx.QueryRow(ctx, "SELECT candidate,base FROM compiled_versions WHERE function_id=$1 AND version=$2", fnID, version).Scan(&candidate, &base)
		if errors.Is(err, pgx.ErrNoRows) {
			return contract.ErrNotFound
		}
		switch {
		case err != nil:
			return err
		case !candidate:
			return ErrNotCandidate
		case base != latest:
			return ErrCompiledMoved
		}
		if _, err := tx.Exec(ctx, "UPDATE compiled_versions SET candidate=false WHERE function_id=$1 AND version=$2", fnID, version); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE compiled_functions SET latest=$2, updated_at=now() WHERE id=$1", fnID, version)
		return err
	})
}

const compiledRunCols = `id,project_id,function_id,version,session_id,status,step,need::text,answer::text,output::text,error,promoted,candidate,steps::text,started_at,updated_at,finished_at`

func scanCompiledRun(row pgx.Row) (CompiledRun, error) {
	var r CompiledRun
	var need, answer, output, steps *string
	err := row.Scan(&r.ID, &r.ProjectID, &r.FunctionID, &r.Version, &r.SessionID, &r.Status, &r.Step, &need, &answer, &output,
		&r.Error, &r.Promoted, &r.Candidate, &steps, &r.StartedAt, &r.UpdatedAt, &r.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, contract.ErrNotFound
	}
	raw := func(s *string) json.RawMessage {
		if s == nil {
			return nil
		}
		return json.RawMessage(*s)
	}
	r.Need, r.Answer, r.Output, r.Steps = raw(need), raw(answer), raw(output), raw(steps)
	return r, err
}

// StartCompiledRun records a run of a compiled function.
func (s *Store) StartCompiledRun(ctx context.Context, project, fnID string, version int, session string) (CompiledRun, error) {
	return scanCompiledRun(s.db.QueryRow(ctx, `INSERT INTO compiled_runs(project_id,function_id,version,session_id)
		VALUES($1,$2,$3,$4) RETURNING `+compiledRunCols, project, fnID, version, session))
}

// CompiledRun returns a run of a project's compiled function.
func (s *Store) CompiledRun(ctx context.Context, project, id string) (CompiledRun, error) {
	return scanCompiledRun(s.db.QueryRow(ctx, "SELECT "+compiledRunCols+" FROM compiled_runs WHERE project_id=$1 AND id=$2", project, id))
}

// CompiledRuns lists a compiled function's runs, newest first, at most 100.
func (s *Store) CompiledRuns(ctx context.Context, project, fnID string) ([]CompiledRun, error) {
	rows, err := s.db.Query(ctx, "SELECT "+compiledRunCols+" FROM compiled_runs WHERE project_id=$1 AND function_id=$2 ORDER BY started_at DESC LIMIT 100", project, fnID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CompiledRun
	for rows.Next() {
		r, err := scanCompiledRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PauseCompiledRun marks a running run as waiting for a repair of a step.
func (s *Store) PauseCompiledRun(ctx context.Context, project, id, step string, need json.RawMessage) error {
	tag, err := s.db.Exec(ctx, `UPDATE compiled_runs SET status='paused', step=$3, need=$4::text::jsonb, answer=NULL, updated_at=now()
		WHERE project_id=$1 AND id=$2 AND status='running'`, project, id, step, string(need))
	if err == nil && tag.RowsAffected() == 0 {
		return contract.ErrNotFound
	}
	return err
}

// ErrNotPaused is returned for an answer to a run that waits for none.
var ErrNotPaused = errors.New("the run is not waiting for a repair")

// AnswerCompiledRun stores the repair a caller sent for a paused run's
// step. The step must be the one the run waits on.
func (s *Store) AnswerCompiledRun(ctx context.Context, project, id, step string, answer json.RawMessage) error {
	tag, err := s.db.Exec(ctx, `UPDATE compiled_runs SET answer=$4::text::jsonb, updated_at=now()
		WHERE project_id=$1 AND id=$2 AND status='paused' AND step=$3 AND answer IS NULL`, project, id, step, string(answer))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		if _, err := s.CompiledRun(ctx, project, id); err != nil {
			return err
		}
		return ErrNotPaused
	}
	return nil
}

// TakeCompiledAnswer returns the answer to a paused run and sets it
// running again; nil while no answer has come.
func (s *Store) TakeCompiledAnswer(ctx context.Context, project, id string) (json.RawMessage, error) {
	var answer *string
	err := s.db.QueryRow(ctx, `UPDATE compiled_runs SET status='running', updated_at=now()
		WHERE project_id=$1 AND id=$2 AND status='paused' AND answer IS NOT NULL RETURNING answer::text`, project, id).Scan(&answer)
	if errors.Is(err, pgx.ErrNoRows) || answer == nil {
		return nil, nil
	}
	return json.RawMessage(*answer), err
}

// ResumeCompiledRun sets a paused run running again without an answer.
func (s *Store) ResumeCompiledRun(ctx context.Context, project, id string) error {
	_, err := s.db.Exec(ctx, "UPDATE compiled_runs SET status='running', updated_at=now() WHERE project_id=$1 AND id=$2 AND status='paused'", project, id)
	return err
}

// FinishCompiledRun records how a run ended.
func (s *Store) FinishCompiledRun(ctx context.Context, project, id, status string, output json.RawMessage, errText string, promoted, candidate int, steps json.RawMessage) error {
	_, err := s.db.Exec(ctx, `UPDATE compiled_runs SET status=$3, output=$4::text::jsonb, error=$5, promoted=$6, candidate=$7, steps=$8::text::jsonb,
		updated_at=now(), finished_at=now() WHERE project_id=$1 AND id=$2 AND status IN ('running','paused')`, project, id, status, jsonText(output), errText, promoted, candidate, jsonText(steps))
	return err
}

// TouchCompiledRun records that the server running a run is still alive.
func (s *Store) TouchCompiledRun(ctx context.Context, project, id string) error {
	_, err := s.db.Exec(ctx, "UPDATE compiled_runs SET updated_at=now() WHERE project_id=$1 AND id=$2 AND status IN ('running','paused')", project, id)
	return err
}

// ErrCompiledRunLost is the error a run gets when the server running it
// stopped.
const ErrCompiledRunLost = "the server that ran it stopped"

// FailStaleCompiledRuns fails running and paused runs that no server has
// touched for idle: the server running them stopped.
func (s *Store) FailStaleCompiledRuns(ctx context.Context, idle time.Duration) (int64, error) {
	tag, err := s.db.Exec(ctx, `UPDATE compiled_runs SET status='failed', error=$2, updated_at=now(), finished_at=now()
		WHERE status IN ('running','paused') AND updated_at<now()-$1*interval '1 millisecond'`, idle.Milliseconds(), ErrCompiledRunLost)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ExpireCompiledRuns deletes runs that started before now minus retention.
func (s *Store) ExpireCompiledRuns(ctx context.Context, retention time.Duration) (int64, error) {
	tag, err := s.db.Exec(ctx, "DELETE FROM compiled_runs WHERE started_at<now()-$1*interval '1 millisecond'", retention.Milliseconds())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
