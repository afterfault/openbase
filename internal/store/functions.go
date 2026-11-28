// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Function is a named, deployable function of a project.
type Function struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"projectId"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// FunctionVersion is one built bundle of a function.
type FunctionVersion struct {
	ID                  string          `json:"id"`
	ProjectID           string          `json:"projectId"`
	FunctionID          string          `json:"functionId"`
	FunctionBuildID     string          `json:"functionBuildId"`
	SessionCreateParams json.RawMessage `json:"sessionCreateParams"`
	UserParamsSchema    json.RawMessage `json:"userParamsSchema,omitempty"`
	CreatedAt           time.Time       `json:"createdAt"`
	UpdatedAt           time.Time       `json:"updatedAt"`
	BundleBlob          string          `json:"-"`
}

// BuiltFunction is a function a build created or updated, with its new version.
type BuiltFunction struct {
	Function
	CreatedVersion FunctionVersion `json:"createdVersion"`
}

// Cause says why a build or invocation failed.
type Cause struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// FunctionBuild is one deployment of an archive.
type FunctionBuild struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectId"`
	Request   struct {
		Entrypoint    string   `json:"entrypoint"`
		FunctionNames []string `json:"functionNames"`
	} `json:"request"`
	Status         string          `json:"status"`
	CreatedAt      time.Time       `json:"createdAt"`
	UpdatedAt      time.Time       `json:"updatedAt"`
	StartedAt      *time.Time      `json:"startedAt"`
	EndedAt        *time.Time      `json:"endedAt,omitempty"`
	ExpiresAt      time.Time       `json:"expiresAt"`
	BuiltFunctions []BuiltFunction `json:"builtFunctions"`
	Cause          *Cause          `json:"cause,omitempty"`
	ArchiveBlob    string          `json:"-"`
}

// Invocation is one run of a function version.
type Invocation struct {
	ID         string          `json:"id"`
	ProjectID  string          `json:"projectId"`
	FunctionID string          `json:"functionId"`
	VersionID  string          `json:"versionId"`
	SessionID  string          `json:"sessionId"`
	Region     string          `json:"region"`
	Params     json.RawMessage `json:"params"`
	Status     string          `json:"status"`
	Results    json.RawMessage `json:"results,omitempty"`
	CreatedAt  time.Time       `json:"createdAt"`
	UpdatedAt  time.Time       `json:"updatedAt"`
	StartedAt  *time.Time      `json:"startedAt"`
	EndedAt    *time.Time      `json:"endedAt,omitempty"`
	ExpiresAt  time.Time       `json:"expiresAt"`
	Cause      *Cause          `json:"cause,omitempty"`
}

// LogLine is one line of build or invocation output.
type LogLine struct {
	Message   string `json:"message"`
	Timestamp int64  `json:"timestamp"`
}

// Function status values.
const (
	FnPending   = "PENDING"
	FnRunning   = "RUNNING"
	FnCompleted = "COMPLETED"
	FnFailed    = "FAILED"
)

const functionCols = "f.id,f.project_id,f.name,f.created_at,f.updated_at"

func scanFunction(row pgx.Row, extra ...any) (Function, error) {
	var f Function
	err := row.Scan(append([]any{&f.ID, &f.ProjectID, &f.Name, &f.CreatedAt, &f.UpdatedAt}, extra...)...)
	return f, missing(err)
}

const versionCols = "v.id,v.project_id,v.function_id,v.build_id,v.session_create_params,v.user_params_schema,v.created_at,v.updated_at,v.bundle_blob"

func scanVersion(row pgx.Row, extra ...any) (FunctionVersion, error) {
	var v FunctionVersion
	err := row.Scan(append([]any{&v.ID, &v.ProjectID, &v.FunctionID, &v.FunctionBuildID, &v.SessionCreateParams, &v.UserParamsSchema, &v.CreatedAt, &v.UpdatedAt, &v.BundleBlob}, extra...)...)
	return v, missing(err)
}

const buildCols = "b.id,b.project_id,b.entrypoint,b.function_names,b.status,b.created_at,b.updated_at,b.started_at,b.ended_at,b.expires_at,b.cause_code,b.cause_message,b.archive_blob"

func scanBuild(row pgx.Row) (FunctionBuild, error) {
	var b FunctionBuild
	var code, message string
	err := row.Scan(&b.ID, &b.ProjectID, &b.Request.Entrypoint, &b.Request.FunctionNames, &b.Status, &b.CreatedAt, &b.UpdatedAt, &b.StartedAt, &b.EndedAt, &b.ExpiresAt, &code, &message, &b.ArchiveBlob)
	if code != "" {
		b.Cause = &Cause{code, message}
	}
	b.BuiltFunctions = []BuiltFunction{}
	return b, missing(err)
}

const invocationCols = "i.id,i.project_id,i.function_id,i.version_id,i.session_id,i.region,i.params,i.status,i.results,i.created_at,i.updated_at,i.started_at,i.ended_at,i.expires_at,i.cause_code,i.cause_message"

func scanInvocation(row pgx.Row) (Invocation, error) {
	var v Invocation
	var code, message string
	err := row.Scan(&v.ID, &v.ProjectID, &v.FunctionID, &v.VersionID, &v.SessionID, &v.Region, &v.Params, &v.Status, &v.Results, &v.CreatedAt, &v.UpdatedAt, &v.StartedAt, &v.EndedAt, &v.ExpiresAt, &code, &message)
	if code != "" {
		v.Cause = &Cause{code, message}
	}
	return v, missing(err)
}

type queried struct {
	rows pgx.Rows
	err  error
}

func collect(rows pgx.Rows, err error) queried { return queried{rows, err} }

func scanAll[T any](q queried, scan func(pgx.Row) (T, error)) ([]T, error) {
	if q.err != nil {
		return nil, q.err
	}
	defer q.rows.Close()
	list := []T{}
	for q.rows.Next() {
		v, err := scan(q.rows)
		if err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return list, q.rows.Err()
}

func (s *Store) count(ctx context.Context, query string, args ...any) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, query, args...).Scan(&n)
	return n, err
}

// Lease is a replica's claim on function work: Owner runs it until Duration
// passes without a renewal.
type Lease struct {
	Owner    string
	Duration time.Duration
}

// CreateBuild records a deployment whose archive is stored in archiveBlob,
// leased to the replica that will run it.
func (s *Store) CreateBuild(ctx context.Context, project, entrypoint, archiveBlob string, l Lease) (FunctionBuild, error) {
	return scanBuild(s.db.QueryRow(ctx, `INSERT INTO function_builds AS b (project_id,entrypoint,archive_blob,owner,lease_until)
		VALUES($1,$2,$3,$4,now()+$5*interval '1 millisecond') RETURNING `+buildCols, project, entrypoint, archiveBlob, l.Owner, l.Duration.Milliseconds()))
}

// StartBuild marks a build RUNNING if owner still holds it.
func (s *Store) StartBuild(ctx context.Context, id, owner string) (FunctionBuild, error) {
	return scanBuild(s.db.QueryRow(ctx, "UPDATE function_builds b SET status='RUNNING',started_at=now(),updated_at=now() WHERE id=$1 AND status='PENDING' AND owner=$2 RETURNING "+buildCols, id, owner))
}

// FailBuild ends a build with a cause.
func (s *Store) FailBuild(ctx context.Context, id string, cause Cause) (FunctionBuild, error) {
	return scanBuild(s.db.QueryRow(ctx, `UPDATE function_builds b SET status='FAILED',cause_code=$2,cause_message=$3,ended_at=now(),updated_at=now(),
		started_at=coalesce(started_at,now()) WHERE id=$1 AND status IN ('PENDING','RUNNING') RETURNING `+buildCols, id, cause.Code, cause.Message))
}

// Manifest is one function a build found, with its bundle.
type Manifest struct {
	Name                string
	SessionCreateParams json.RawMessage
	UserParamsSchema    json.RawMessage
	BundleBlob          string
}

// CompleteBuild creates or updates each function and gives it a new version.
func (s *Store) CompleteBuild(ctx context.Context, id string, manifests []Manifest) (FunctionBuild, error) {
	var b FunctionBuild
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var project string
		if err := tx.QueryRow(ctx, "SELECT project_id FROM function_builds WHERE id=$1 AND status='RUNNING' FOR UPDATE", id).Scan(&project); err != nil {
			return missing(err)
		}
		names := make([]string, 0, len(manifests))
		for _, m := range manifests {
			var fn string
			if err := tx.QueryRow(ctx, `INSERT INTO functions(project_id,name) VALUES($1,$2)
				ON CONFLICT (project_id,name) DO UPDATE SET updated_at=now() RETURNING id`, project, m.Name).Scan(&fn); err != nil {
				return err
			}
			params := m.SessionCreateParams
			if len(params) == 0 {
				params = json.RawMessage("{}")
			}
			if _, err := tx.Exec(ctx, `INSERT INTO function_versions(project_id,function_id,build_id,session_create_params,user_params_schema,bundle_blob)
				VALUES($1,$2,$3,$4,$5,$6)`, project, fn, id, params, nullJSON(m.UserParamsSchema), m.BundleBlob); err != nil {
				return err
			}
			names = append(names, m.Name)
		}
		var err error
		b, err = scanBuild(tx.QueryRow(ctx, "UPDATE function_builds b SET status='COMPLETED',function_names=$2,ended_at=now(),updated_at=now() WHERE id=$1 RETURNING "+buildCols, id, names))
		return err
	})
	if err != nil {
		return b, err
	}
	return b, s.builtFunctions(ctx, &b)
}

func nullJSON(b json.RawMessage) any {
	if len(b) == 0 || string(b) == "null" {
		return nil
	}
	return b
}

func (s *Store) builtFunctions(ctx context.Context, b *FunctionBuild) error {
	rows, err := s.db.Query(ctx, "SELECT "+versionCols+","+functionCols+" FROM function_versions v JOIN functions f ON f.id=v.function_id WHERE v.build_id=$1 ORDER BY f.name", b.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	b.BuiltFunctions = []BuiltFunction{}
	for rows.Next() {
		var bf BuiltFunction
		bf.CreatedVersion, err = scanVersion(rows, &bf.ID, &bf.ProjectID, &bf.Name, &bf.CreatedAt, &bf.UpdatedAt)
		if err != nil {
			return err
		}
		b.BuiltFunctions = append(b.BuiltFunctions, bf)
	}
	return rows.Err()
}

// GetBuild returns one build of the project with the functions it built.
func (s *Store) GetBuild(ctx context.Context, project, id string) (FunctionBuild, error) {
	b, err := scanBuild(s.db.QueryRow(ctx, "SELECT "+buildCols+" FROM function_builds b WHERE b.project_id=$1 AND b.id=$2", project, id))
	if err != nil {
		return b, err
	}
	return b, s.builtFunctions(ctx, &b)
}

// Builds pages a project's builds, newest first, optionally by status.
func (s *Store) Builds(ctx context.Context, project, status string, offset, limit int) ([]FunctionBuild, int, error) {
	list, err := scanAll(collect(s.db.Query(ctx, "SELECT "+buildCols+" FROM function_builds b WHERE b.project_id=$1 AND ($2='' OR b.status=$2) ORDER BY b.created_at DESC,b.id DESC OFFSET $3 LIMIT $4", project, status, offset, limit)), scanBuild)
	if err != nil {
		return nil, 0, err
	}
	for i := range list {
		if err := s.builtFunctions(ctx, &list[i]); err != nil {
			return nil, 0, err
		}
	}
	n, err := s.count(ctx, "SELECT count(*) FROM function_builds WHERE project_id=$1 AND ($2='' OR status=$2)", project, status)
	return list, n, err
}

// Functions pages a project's functions, newest first.
func (s *Store) Functions(ctx context.Context, project string, offset, limit int) ([]Function, int, error) {
	list, err := scanAll(collect(s.db.Query(ctx, "SELECT "+functionCols+" FROM functions f WHERE f.project_id=$1 ORDER BY f.created_at DESC,f.id DESC OFFSET $2 LIMIT $3", project, offset, limit)), func(r pgx.Row) (Function, error) { return scanFunction(r) })
	if err != nil {
		return nil, 0, err
	}
	n, err := s.count(ctx, "SELECT count(*) FROM functions WHERE project_id=$1", project)
	return list, n, err
}

// GetFunction returns one function of the project.
func (s *Store) GetFunction(ctx context.Context, project, id string) (Function, error) {
	return scanFunction(s.db.QueryRow(ctx, "SELECT "+functionCols+" FROM functions f WHERE f.project_id=$1 AND f.id=$2", project, id))
}

// Versions pages a function's versions, newest first.
func (s *Store) Versions(ctx context.Context, project, function string, offset, limit int) ([]FunctionVersion, int, error) {
	list, err := scanAll(collect(s.db.Query(ctx, "SELECT "+versionCols+" FROM function_versions v WHERE v.project_id=$1 AND v.function_id=$2 ORDER BY v.created_at DESC,v.id DESC OFFSET $3 LIMIT $4", project, function, offset, limit)), func(r pgx.Row) (FunctionVersion, error) { return scanVersion(r) })
	if err != nil {
		return nil, 0, err
	}
	n, err := s.count(ctx, "SELECT count(*) FROM function_versions WHERE project_id=$1 AND function_id=$2", project, function)
	return list, n, err
}

// GetVersion returns one version of the project.
func (s *Store) GetVersion(ctx context.Context, project, id string) (FunctionVersion, error) {
	return scanVersion(s.db.QueryRow(ctx, "SELECT "+versionCols+" FROM function_versions v WHERE v.project_id=$1 AND v.id=$2", project, id))
}

// LatestVersion returns a function's newest version.
func (s *Store) LatestVersion(ctx context.Context, project, function string) (FunctionVersion, error) {
	return scanVersion(s.db.QueryRow(ctx, "SELECT "+versionCols+" FROM function_versions v WHERE v.project_id=$1 AND v.function_id=$2 ORDER BY v.created_at DESC,v.id DESC LIMIT 1", project, function))
}

// CreateInvocation records a PENDING invocation bound to the ID its session
// will have, leased to the replica that will run it.
func (s *Store) CreateInvocation(ctx context.Context, v FunctionVersion, session, region string, params json.RawMessage, expires time.Time, l Lease) (Invocation, error) {
	return scanInvocation(s.db.QueryRow(ctx, `INSERT INTO function_invocations AS i (project_id,function_id,version_id,session_id,region,params,expires_at,owner,lease_until)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,now()+$9*interval '1 millisecond') RETURNING `+invocationCols, v.ProjectID, v.FunctionID, v.ID, session, region, params, expires,
		l.Owner, l.Duration.Milliseconds()))
}

// StartInvocation marks an invocation RUNNING if owner still holds it.
func (s *Store) StartInvocation(ctx context.Context, id, owner string) (Invocation, error) {
	return scanInvocation(s.db.QueryRow(ctx, "UPDATE function_invocations i SET status='RUNNING',started_at=now(),updated_at=now() WHERE id=$1 AND status='PENDING' AND owner=$2 RETURNING "+invocationCols, id, owner))
}

// FinishInvocation ends an invocation with its results or a cause.
func (s *Store) FinishInvocation(ctx context.Context, id string, results json.RawMessage, cause *Cause) (Invocation, error) {
	status, code, message := FnCompleted, "", ""
	if cause != nil {
		status, code, message = FnFailed, cause.Code, cause.Message
	}
	return scanInvocation(s.db.QueryRow(ctx, `UPDATE function_invocations i SET status=$2,results=$3,cause_code=$4,cause_message=$5,
		started_at=coalesce(started_at,now()),ended_at=now(),updated_at=now() WHERE id=$1 AND status IN ('PENDING','RUNNING') RETURNING `+invocationCols,
		id, status, nullJSON(results), code, message))
}

// GetInvocation returns one invocation of the project.
func (s *Store) GetInvocation(ctx context.Context, project, id string) (Invocation, error) {
	return scanInvocation(s.db.QueryRow(ctx, "SELECT "+invocationCols+" FROM function_invocations i WHERE i.project_id=$1 AND i.id=$2", project, id))
}

// Invocations pages invocations, newest first, of one version, or of the
// whole project when version is empty, optionally by status.
func (s *Store) Invocations(ctx context.Context, project, version, status string, offset, limit int) ([]Invocation, int, error) {
	list, err := scanAll(collect(s.db.Query(ctx, "SELECT "+invocationCols+` FROM function_invocations i WHERE i.project_id=$1 AND ($2='' OR i.version_id=$2)
		AND ($3='' OR i.status=$3) ORDER BY i.created_at DESC,i.id DESC OFFSET $4 LIMIT $5`, project, version, status, offset, limit)), scanInvocation)
	if err != nil {
		return nil, 0, err
	}
	n, err := s.count(ctx, "SELECT count(*) FROM function_invocations WHERE project_id=$1 AND ($2='' OR version_id=$2) AND ($3='' OR status=$3)", project, version, status)
	return list, n, err
}

// RenewFunctionLeases extends the leases of every unfinished build and
// invocation owner holds.
func (s *Store) RenewFunctionLeases(ctx context.Context, l Lease) error {
	for _, table := range []string{"function_builds", "function_invocations"} {
		if _, err := s.db.Exec(ctx, "UPDATE "+table+" SET lease_until=now()+$2*interval '1 millisecond' WHERE owner=$1 AND status IN ('PENDING','RUNNING')",
			l.Owner, l.Duration.Milliseconds()); err != nil {
			return err
		}
	}
	return nil
}

// HandBack ends owner's lease on an unfinished build or invocation at once, so
// the next sweep on any replica fails it. A replica that stops mid-run uses it.
func (s *Store) HandBack(ctx context.Context, id, owner string) error {
	for _, table := range []string{"function_builds", "function_invocations"} {
		if _, err := s.db.Exec(ctx, "UPDATE "+table+" SET lease_until=now()-interval '1 second' WHERE id=$1 AND owner=$2 AND status IN ('PENDING','RUNNING')", id, owner); err != nil {
			return err
		}
	}
	return nil
}

// FailAbandoned fails the unfinished builds and invocations whose owner's
// lease has lapsed (the replica that ran them stopped) and returns them.
// Work other replicas still hold is left alone.
func (s *Store) FailAbandoned(ctx context.Context) ([]FunctionBuild, []Invocation, error) {
	builds, err := scanAll(collect(s.db.Query(ctx, `UPDATE function_builds b SET status='FAILED',cause_code='TIMED_OUT',cause_message='the server running the build stopped',
		started_at=coalesce(started_at,now()),ended_at=now(),updated_at=now() WHERE status IN ('PENDING','RUNNING') AND lease_until<now() RETURNING `+buildCols)), scanBuild)
	if err != nil {
		return nil, nil, err
	}
	invs, err := scanAll(collect(s.db.Query(ctx, `UPDATE function_invocations i SET status='FAILED',cause_code='INTERNAL_ERROR',cause_message='the server running the invocation stopped',
		started_at=coalesce(started_at,now()),ended_at=now(),updated_at=now() WHERE status IN ('PENDING','RUNNING') AND lease_until<now() RETURNING `+invocationCols)), scanInvocation)
	return builds, invs, err
}

// JobLeased reports whether a job container ("build-<id>" or "invoke-<id>")
// runs work that owner still holds an unexpired lease on.
func (s *Store) JobLeased(ctx context.Context, job, owner string) (bool, error) {
	kind, id, _ := strings.Cut(job, "-")
	table := map[string]string{"build": "function_builds", "invoke": "function_invocations"}[kind]
	if table == "" || owner == "" {
		return false, nil
	}
	var live bool
	err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM "+table+" WHERE id=$1 AND owner=$2 AND status IN ('PENDING','RUNNING') AND lease_until>now())", id, owner).Scan(&live)
	return live, err
}

// TrackFunctionBlob records a blob before it is written, so it can be
// collected once nothing references it.
func (s *Store) TrackFunctionBlob(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, "INSERT INTO function_blobs(id) VALUES($1) ON CONFLICT DO NOTHING", id)
	return err
}

// ForgetFunctionBlob drops the record of a blob that was removed.
func (s *Store) ForgetFunctionBlob(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, "DELETE FROM function_blobs WHERE id=$1", id)
	return err
}

// ExpireFunctionRecords deletes invocations and builds past their expiresAt,
// with their logs. A build that produced versions keeps its row, which the
// versions reference, but loses its logs. Unfinished work is never deleted.
func (s *Store) ExpireFunctionRecords(ctx context.Context) (int64, error) {
	var total int64
	for _, q := range []string{
		`DELETE FROM function_invocations WHERE id IN (SELECT id FROM function_invocations WHERE expires_at<now() AND status IN ('COMPLETED','FAILED') LIMIT 1000)`,
		`DELETE FROM function_builds WHERE id IN (SELECT b.id FROM function_builds b WHERE b.expires_at<now() AND b.status IN ('COMPLETED','FAILED')
			AND NOT EXISTS (SELECT FROM function_versions v WHERE v.build_id=b.id) LIMIT 1000)`,
		`DELETE FROM function_logs WHERE seq IN (SELECT l.seq FROM function_logs l JOIN function_builds b ON b.id=l.build_id
			WHERE b.expires_at<now() AND b.status IN ('COMPLETED','FAILED') LIMIT 10000)`,
	} {
		tag, err := s.db.Exec(ctx, q)
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
	}
	return total, nil
}

// CollectFunctionBlobs removes archive and bundle blobs that no unfinished
// build and no version references (their functions or projects were deleted,
// or a build failed after storing them). Blobs younger than an hour are kept,
// since their build may still be recording them.
func (s *Store) CollectFunctionBlobs(ctx context.Context, remove func(context.Context, string) error) error {
	rows, err := s.db.Query(ctx, `SELECT id FROM function_blobs fb WHERE created_at<now()-interval '1 hour'
		AND NOT EXISTS (SELECT FROM function_versions v WHERE v.bundle_blob=fb.id)
		AND NOT EXISTS (SELECT FROM function_builds b WHERE b.archive_blob=fb.id AND b.status IN ('PENDING','RUNNING')) LIMIT 100`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := remove(ctx, id); err != nil {
			return err
		}
		if err := s.ForgetFunctionBlob(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// AppendFunctionLogs adds output lines to a build or invocation.
func (s *Store) AppendFunctionLogs(ctx context.Context, owner string, lines []string) error {
	if len(lines) == 0 {
		return nil
	}
	_, err := s.db.Exec(ctx, `INSERT INTO function_logs(owner_id,message,build_id,invocation_id)
		SELECT $1,unnest($2::text[]),(SELECT id FROM function_builds WHERE id=$1),(SELECT id FROM function_invocations WHERE id=$1)`, owner, lines)
	return err
}

// FunctionLogs returns a build's or invocation's output in order.
func (s *Store) FunctionLogs(ctx context.Context, owner string) ([]LogLine, error) {
	return scanAll(collect(s.db.Query(ctx, "SELECT message,logged_at FROM function_logs WHERE owner_id=$1 ORDER BY seq LIMIT 10000", owner)), func(r pgx.Row) (LogLine, error) {
		var l LogLine
		var at time.Time
		err := r.Scan(&l.Message, &at)
		l.Timestamp = at.UnixMilli()
		return l, err
	})
}
