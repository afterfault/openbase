// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// Size limits for run records, in bytes.
const (
	maxRunMetadata = 16 << 10
	maxStepPayload = 64 << 10
	maxRunText     = 16 << 10
	maxRunBody     = 512 << 10
	exportPage     = 500
)

var runStatuses = []string{store.RunRunning, store.RunCompleted, store.RunPassed, store.RunFailed, store.RunError, store.RunAborted}

func (a *API) runRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"POST /v1/x/runs": a.createRun, "GET /v1/x/runs": a.listRuns,
		"GET /v1/x/runs/{id}": a.getRun, "PATCH /v1/x/runs/{id}": a.updateRun,
		"POST /v1/x/runs/{id}/steps": a.addStep, "GET /v1/x/runs/{id}/steps": a.listSteps,
		"GET /v1/x/runs/{id}/export": a.exportRun,
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
	m.HandleFunc("POST /v1/x/runs/{id}/verdicts", a.graderOrKey(a.addVerdict))
	m.HandleFunc("GET /v1/x/runs/{id}/verdicts", a.graderOrKey(a.listVerdicts))
}

// graderOrKey accepts a run's grader token in ?token= instead of an API key.
// The token authenticates only the run in the path.
func (a *API) graderOrKey(fn endpoint) http.HandlerFunc {
	keyed := a.secured(fn)
	return func(w http.ResponseWriter, r *http.Request) {
		token := r.URL.Query().Get("token")
		if token == "" {
			keyed(w, r)
			return
		}
		id := r.PathValue("id")
		if !a.signer.VerifyGrader(id, token) {
			fail(w, contract.ErrUnauthorized)
			return
		}
		run, err := a.db.LookupRun(r.Context(), id)
		if err == nil && graderExpired(run, time.Now()) {
			err = problem{http.StatusForbidden, "this grader link stopped working 30 days after the run ended; use a project API key"}
		}
		if err == nil {
			err = fn(w, r, store.Project{ID: run.ProjectID})
		}
		if err != nil {
			fail(w, err)
		}
	}
}

// graderWindow is how long after a run ends its grader link still accepts
// verdicts. Tokens stay stateless: the run's end time bounds them.
const graderWindow = 30 * 24 * time.Hour

func graderExpired(run store.Run, now time.Time) bool {
	return run.EndedAt != nil && now.Sub(*run.EndedAt) > graderWindow
}

// runErr maps the store's run errors to API problems; fail handles the rest.
func runErr(err error) error {
	switch {
	case errors.Is(err, store.ErrRunEnded):
		return problem{http.StatusConflict, "run has already ended: steps and status changes are accepted only while status is running"}
	case errors.Is(err, store.ErrInvalidCursor):
		return bad("invalid cursor: pass the nextCursor value of a previous page")
	}
	return err
}

// decodeStrict reads one JSON object into dst, rejecting unknown fields with
// a message that names the field and the fields allowed.
func decodeStrict(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxRunBody)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return bad(fmt.Sprintf("request body exceeds %d bytes", maxRunBody))
		}
		return bad("could not read the request body")
	}
	return decodeRunJSON(data, dst)
}

func decodeRunJSON(data []byte, dst any) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return bad("expected a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var typeErr *json.UnmarshalTypeError
		var syntaxErr *json.SyntaxError
		switch {
		case errors.As(err, &typeErr):
			return bad(fmt.Sprintf("%s must be %s", typeErr.Field, describeType(typeErr.Type)))
		case errors.As(err, &syntaxErr):
			return bad(fmt.Sprintf("invalid JSON at byte %d", syntaxErr.Offset))
		case strings.HasPrefix(err.Error(), "json: unknown field "):
			return bad(fmt.Sprintf("unknown field %s; allowed fields: %s", strings.TrimPrefix(err.Error(), "json: unknown field "), fieldNames(dst)))
		}
		return bad("invalid JSON request body")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return bad("expected a single JSON object")
	}
	return nil
}

func describeType(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return "a string"
	case reflect.Bool:
		return "a boolean"
	case reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.Int, reflect.Int64, reflect.Int32:
		return "an integer"
	case reflect.Struct:
		return "a JSON object"
	}
	return "valid JSON"
}

func fieldNames(dst any) string {
	t := reflect.TypeOf(dst)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	var names []string
	for f := range t.Fields() {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
			names = append(names, name)
		}
	}
	return strings.Join(names, ", ")
}

func checkText(name, s string, limit int) error {
	switch {
	case len(s) > limit:
		return bad(fmt.Sprintf("%s is %d bytes; the limit is %d", name, len(s), limit))
	case !utf8.ValidString(s):
		return bad(name + " must be valid UTF-8")
	case strings.ContainsRune(s, 0):
		return bad(name + " must not contain NUL characters")
	}
	return nil
}

// checkObject validates an optional JSON object such as metadata.
func checkObject(name string, raw json.RawMessage, limit int) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > limit {
		return nil, bad(fmt.Sprintf("%s is %d bytes; the limit is %d", name, len(raw), limit))
	}
	if raw[0] != '{' {
		return nil, bad(name + " must be a JSON object")
	}
	if bytes.Contains(raw, []byte(`\u0000`)) {
		return nil, bad(name + " must not contain \\u0000")
	}
	return raw, nil
}

// checkPayload validates an optional value of any JSON type; null is absent.
func checkPayload(name string, raw json.RawMessage, limit int) (json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if len(raw) > limit {
		return nil, bad(fmt.Sprintf("%s is %d bytes; the limit is %d", name, len(raw), limit))
	}
	return raw, nil
}

func checkScore(name string, v *float64) error {
	if v != nil && (math.IsNaN(*v) || *v < 0 || *v > 1) {
		return bad(name + " must be a number from 0 to 1")
	}
	return nil
}

func checkCost(c *store.Cost) error {
	if c == nil {
		return nil
	}
	if c.USD != nil && (math.IsNaN(*c.USD) || math.IsInf(*c.USD, 0) || *c.USD < 0) {
		return bad("cost.usd must be a non-negative number")
	}
	if (c.InputTokens != nil && *c.InputTokens < 0) || (c.OutputTokens != nil && *c.OutputTokens < 0) {
		return bad("cost.inputTokens and cost.outputTokens must be non-negative integers")
	}
	return nil
}

func checkStatus(s string) error {
	for _, v := range runStatuses {
		if s == v {
			return nil
		}
	}
	return bad("status must be one of " + strings.Join(runStatuses, ", "))
}

func checkID(name, id string) error {
	if id == "" || len(id) > 128 {
		return bad(name + " must be 1 to 128 characters")
	}
	for _, c := range id {
		if !idChar(c) {
			return bad(name + " may contain only letters, digits, - and _")
		}
	}
	return nil
}

func idChar(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}

type createRunRequest struct {
	SessionID string          `json:"sessionId"`
	Task      string          `json:"task"`
	Model     string          `json:"model"`
	Metadata  json.RawMessage `json:"metadata"`
}

func (req createRunRequest) run(project string) (store.Run, error) {
	if req.SessionID != "" {
		if err := checkID("sessionId", req.SessionID); err != nil {
			return store.Run{}, err
		}
	}
	if err := checkText("task", req.Task, maxRunText); err != nil {
		return store.Run{}, err
	}
	if err := checkText("model", req.Model, 200); err != nil {
		return store.Run{}, err
	}
	meta, err := checkObject("metadata", req.Metadata, maxRunMetadata)
	if err != nil {
		return store.Run{}, err
	}
	return store.Run{ProjectID: project, SessionID: req.SessionID, Source: "api", Task: req.Task, Model: req.Model, Metadata: meta}, nil
}

type updateRunRequest struct {
	Status    *string         `json:"status"`
	Outcome   *string         `json:"outcome"`
	Score     *float64        `json:"score"`
	Cost      *store.Cost     `json:"cost"`
	Metadata  json.RawMessage `json:"metadata"`
	SessionID *string         `json:"sessionId"`
}

func (req updateRunRequest) update() (store.RunUpdate, error) {
	u := store.RunUpdate{Status: req.Status, Outcome: req.Outcome, Score: req.Score, Cost: req.Cost, SessionID: req.SessionID}
	if req.Status == nil && req.Outcome == nil && req.Score == nil && req.Cost == nil && len(req.Metadata) == 0 && req.SessionID == nil {
		return u, bad("nothing to update: set one of status, outcome, score, cost, metadata, sessionId")
	}
	if req.Status != nil {
		if err := checkStatus(*req.Status); err != nil {
			return u, err
		}
	}
	if req.Outcome != nil {
		if err := checkText("outcome", *req.Outcome, maxRunText); err != nil {
			return u, err
		}
	}
	if req.SessionID != nil && *req.SessionID != "" {
		if err := checkID("sessionId", *req.SessionID); err != nil {
			return u, err
		}
	}
	if err := checkScore("score", req.Score); err != nil {
		return u, err
	}
	if err := checkCost(req.Cost); err != nil {
		return u, err
	}
	var err error
	u.Metadata, err = checkObject("metadata", req.Metadata, maxRunMetadata)
	return u, err
}

type stepRequest struct {
	Kind         string          `json:"kind"`
	Name         string          `json:"name"`
	SessionID    string          `json:"sessionId"`
	Input        json.RawMessage `json:"input"`
	Output       json.RawMessage `json:"output"`
	Error        string          `json:"error"`
	StartedAt    string          `json:"startedAt"`
	DurationMs   int64           `json:"durationMs"`
	ScreenshotID string          `json:"screenshotId"`
}

func (req stepRequest) step() (store.Step, error) {
	st := store.Step{Kind: req.Kind, Name: req.Name, SessionID: req.SessionID, Error: req.Error, DurationMs: req.DurationMs, ScreenshotID: req.ScreenshotID}
	if st.Kind == "" {
		st.Kind = "tool"
	}
	if st.Kind != "tool" && st.Kind != "cdp" && st.Kind != "note" {
		return st, bad("kind must be one of tool, cdp, note")
	}
	if strings.TrimSpace(st.Name) == "" {
		return st, bad("name is required: the tool or CDP method name")
	}
	if err := checkText("name", st.Name, 256); err != nil {
		return st, err
	}
	if err := checkText("error", st.Error, maxRunText); err != nil {
		return st, err
	}
	if st.SessionID != "" {
		if err := checkID("sessionId", st.SessionID); err != nil {
			return st, err
		}
	}
	if st.ScreenshotID != "" {
		if err := checkID("screenshotId", st.ScreenshotID); err != nil {
			return st, err
		}
	}
	if st.DurationMs < 0 || st.DurationMs > 7*24*3600*1000 {
		return st, bad("durationMs must be from 0 to 604800000")
	}
	if req.StartedAt != "" {
		t, err := time.Parse(time.RFC3339Nano, req.StartedAt)
		if err != nil {
			return st, bad("startedAt must be an RFC 3339 timestamp such as 2026-01-02T15:04:05.123Z")
		}
		st.StartedAt = t
	}
	var err error
	if st.Input, err = checkPayload("input", req.Input, maxStepPayload); err != nil {
		return st, err
	}
	st.Output, err = checkPayload("output", req.Output, maxStepPayload)
	return st, err
}

type verdictRequest struct {
	Grader  string          `json:"grader"`
	Passed  *bool           `json:"passed"`
	Score   *float64        `json:"score"`
	Reason  string          `json:"reason"`
	Details json.RawMessage `json:"details"`
}

func (req verdictRequest) verdict() (store.Verdict, error) {
	v := store.Verdict{Grader: req.Grader, Passed: req.Passed, Score: req.Score, Reason: req.Reason}
	if req.Passed == nil && req.Score == nil {
		return v, bad("a verdict needs passed, score or both")
	}
	if err := checkScore("score", req.Score); err != nil {
		return v, err
	}
	if err := checkText("grader", req.Grader, 200); err != nil {
		return v, err
	}
	if err := checkText("reason", req.Reason, maxRunText); err != nil {
		return v, err
	}
	var err error
	v.Details, err = checkPayload("details", req.Details, maxStepPayload)
	return v, err
}

// sessionOf confirms that a session belongs to the project.
func (a *API) sessionOf(ctx context.Context, project, id string) error {
	_, err := a.db.Get(ctx, project, id)
	if errors.Is(err, contract.ErrNotFound) {
		return problem{http.StatusNotFound, "session " + id + " was not found in this project"}
	}
	return err
}

func (a *API) graderURL(id string) string {
	return a.cfg.PublicURL + "/v1/x/runs/" + url.PathEscape(id) + "/verdicts?" + url.Values{"token": {a.signer.GraderToken(id)}}.Encode()
}

type runView struct {
	store.Run
	GraderURL string          `json:"graderUrl"`
	Verdicts  []store.Verdict `json:"verdicts,omitempty"`
}

func (a *API) createRun(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var req createRunRequest
	if err := decodeStrict(w, r, &req); err != nil {
		return err
	}
	run, err := req.run(p.ID)
	if err != nil {
		return err
	}
	if run.SessionID != "" {
		if err := a.sessionOf(r.Context(), p.ID, run.SessionID); err != nil {
			return err
		}
	}
	created, err := a.db.CreateRun(r.Context(), run)
	if err != nil {
		return err
	}
	write(w, http.StatusCreated, runView{Run: created, GraderURL: a.graderURL(created.ID)})
	return nil
}

func queryInt(q url.Values, name string, def, lo, hi int) (int, error) {
	s := q.Get(name)
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < lo || n > hi {
		return 0, bad(fmt.Sprintf("%s must be an integer from %d to %d", name, lo, hi))
	}
	return n, nil
}

func (a *API) listRuns(w http.ResponseWriter, r *http.Request, p store.Project) error {
	q := r.URL.Query()
	limit, err := queryInt(q, "limit", 50, 1, 200)
	if err != nil {
		return err
	}
	f := store.RunFilter{SessionID: q.Get("sessionId"), Status: q.Get("status"), Cursor: q.Get("cursor"), Limit: limit}
	if f.Status != "" {
		if err := checkStatus(f.Status); err != nil {
			return err
		}
	}
	list, next, err := a.db.Runs(r.Context(), p.ID, f)
	if err != nil {
		return runErr(err)
	}
	out := map[string]any{"runs": list}
	if next != "" {
		out["nextCursor"] = next
	}
	write(w, 200, out)
	return nil
}

func (a *API) getRun(w http.ResponseWriter, r *http.Request, p store.Project) error {
	run, err := a.db.Run(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	verdicts, err := a.db.Verdicts(r.Context(), p.ID, run.ID)
	if err != nil {
		return err
	}
	write(w, 200, runView{Run: run, GraderURL: a.graderURL(run.ID), Verdicts: verdicts})
	return nil
}

func (a *API) updateRun(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var req updateRunRequest
	if err := decodeStrict(w, r, &req); err != nil {
		return err
	}
	u, err := req.update()
	if err != nil {
		return err
	}
	if u.SessionID != nil && *u.SessionID != "" {
		if err := a.sessionOf(r.Context(), p.ID, *u.SessionID); err != nil {
			return err
		}
	}
	run, err := a.db.UpdateRun(r.Context(), p.ID, r.PathValue("id"), u)
	if err != nil {
		return runErr(err)
	}
	write(w, 200, run)
	return nil
}

func (a *API) addStep(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var req stepRequest
	if err := decodeStrict(w, r, &req); err != nil {
		return err
	}
	st, err := req.step()
	if err != nil {
		return err
	}
	if st.SessionID != "" {
		if err := a.sessionOf(r.Context(), p.ID, st.SessionID); err != nil {
			return err
		}
	}
	added, err := a.db.AddStep(r.Context(), p.ID, r.PathValue("id"), st)
	if err != nil {
		return runErr(err)
	}
	write(w, http.StatusCreated, added)
	return nil
}

func (a *API) listSteps(w http.ResponseWriter, r *http.Request, p store.Project) error {
	q := r.URL.Query()
	after, err := queryInt(q, "after", 0, 0, math.MaxInt32)
	if err != nil {
		return err
	}
	limit, err := queryInt(q, "limit", 100, 1, 1000)
	if err != nil {
		return err
	}
	steps, err := a.db.Steps(r.Context(), p.ID, r.PathValue("id"), after, limit)
	if err != nil {
		return err
	}
	out := map[string]any{"steps": steps}
	if len(steps) == limit {
		out["nextAfter"] = steps[len(steps)-1].Seq
	}
	write(w, 200, out)
	return nil
}

func (a *API) addVerdict(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var req verdictRequest
	if err := decodeStrict(w, r, &req); err != nil {
		return err
	}
	v, err := req.verdict()
	if err != nil {
		return err
	}
	added, err := a.db.AddVerdict(r.Context(), p.ID, r.PathValue("id"), v)
	if err != nil {
		return err
	}
	write(w, http.StatusCreated, added)
	return nil
}

func (a *API) listVerdicts(w http.ResponseWriter, r *http.Request, p store.Project) error {
	list, err := a.db.Verdicts(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"verdicts": list})
	return nil
}

func (a *API) exportRun(w http.ResponseWriter, r *http.Request, p store.Project) error {
	ctx := r.Context()
	run, err := a.db.Run(ctx, p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="run-`+run.ID+`.jsonl"`)
	w.WriteHeader(http.StatusOK)
	flush := func() {}
	if f, ok := w.(http.Flusher); ok {
		flush = f.Flush
	}
	err = writeExport(json.NewEncoder(w), flush, run,
		func(after int) ([]store.Step, error) { return a.db.Steps(ctx, p.ID, run.ID, after, exportPage) },
		func() ([]store.Verdict, error) { return a.db.Verdicts(ctx, p.ID, run.ID) })
	if err != nil && ctx.Err() == nil {
		// The status line is already sent; the last line tells the reader the
		// export is incomplete.
		_ = json.NewEncoder(w).Encode(map[string]string{"type": "error", "message": "export interrupted; retry the request"})
	}
	return nil
}

// writeExport streams a run as JSON lines, paging through its steps.
func writeExport(enc *json.Encoder, flush func(), run store.Run, steps func(after int) ([]store.Step, error), verdicts func() ([]store.Verdict, error)) error {
	if err := enc.Encode(struct {
		Type string `json:"type"`
		store.Run
	}{"run", run}); err != nil {
		return err
	}
	for after := 0; ; {
		page, err := steps(after)
		if err != nil {
			return err
		}
		for _, st := range page {
			if err := enc.Encode(struct {
				Type string `json:"type"`
				store.Step
			}{"step", st}); err != nil {
				return err
			}
		}
		flush()
		if len(page) < exportPage {
			break
		}
		after = page[len(page)-1].Seq
	}
	list, err := verdicts()
	if err != nil {
		return err
	}
	for _, v := range list {
		if err := enc.Encode(struct {
			Type string `json:"type"`
			store.Verdict
		}{"verdict", v}); err != nil {
			return err
		}
	}
	flush()
	return nil
}
