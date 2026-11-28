// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/store"
)

func wantBad(t *testing.T, err error, contains string) {
	t.Helper()
	var p problem
	if !errors.As(err, &p) || p.code != 400 || !strings.Contains(p.message, contains) {
		t.Errorf("got %v, want 400 containing %q", err, contains)
	}
}

func TestRunDecodeIsStrictAndActionable(t *testing.T) {
	var c createRunRequest
	wantBad(t, decodeRunJSON([]byte(`{"task":"x","taks":"y"}`), &c), `unknown field "taks"; allowed fields: sessionId, task, model, metadata`)
	wantBad(t, decodeRunJSON([]byte(`[1]`), &c), "expected a JSON object")
	wantBad(t, decodeRunJSON([]byte(`{"task":1}`), &c), "task must be a string")
	wantBad(t, decodeRunJSON([]byte(`{"task":"x"} {}`), &c), "single JSON object")
	wantBad(t, decodeRunJSON([]byte(`{"task":`), &c), "invalid JSON")
	var u updateRunRequest
	wantBad(t, decodeRunJSON([]byte(`{"cost":{"usd":1,"euros":2}}`), &u), `unknown field "euros"`)
	wantBad(t, decodeRunJSON([]byte(`{"score":"high"}`), &u), "score must be a number")
	var s stepRequest
	wantBad(t, decodeRunJSON([]byte(`{"name":"x","durationMs":1.5}`), &s), "durationMs must be an integer")
	if err := decodeRunJSON([]byte(` {"task":"ok","metadata":{"a":1}} `), &c); err != nil || c.Task != "ok" {
		t.Fatalf("valid body rejected: %v", err)
	}
}

func TestRunValidation(t *testing.T) {
	big := json.RawMessage(`{"k":"` + strings.Repeat("a", maxRunMetadata) + `"}`)
	_, err := createRunRequest{Metadata: big}.run("p")
	wantBad(t, err, "metadata is")
	_, err = createRunRequest{Metadata: json.RawMessage(`[1]`)}.run("p")
	wantBad(t, err, "metadata must be a JSON object")
	_, err = createRunRequest{Metadata: json.RawMessage(`{"a":"\u0000"}`)}.run("p")
	wantBad(t, err, "must not contain")
	_, err = createRunRequest{SessionID: "../x"}.run("p")
	wantBad(t, err, "sessionId may contain only")
	if r, err := (createRunRequest{Task: "t", Model: "m", SessionID: "abc-1"}).run("p"); err != nil || r.Source != "api" || r.ProjectID != "p" {
		t.Fatalf("valid run rejected: %+v %v", r, err)
	}

	str := func(s string) *string { return &s }
	num := func(f float64) *float64 { return &f }
	_, err = updateRunRequest{}.update()
	wantBad(t, err, "nothing to update")
	_, err = updateRunRequest{Status: str("done")}.update()
	wantBad(t, err, "status must be one of running, completed, passed, failed, error, aborted")
	_, err = updateRunRequest{Score: num(1.5)}.update()
	wantBad(t, err, "score must be a number from 0 to 1")
	_, err = updateRunRequest{Cost: &store.Cost{USD: num(-1)}}.update()
	wantBad(t, err, "cost.usd")
	_, err = updateRunRequest{Outcome: str("a\x00b")}.update()
	wantBad(t, err, "NUL")
	if u, err := (updateRunRequest{Status: str("passed"), Score: num(1)}).update(); err != nil || *u.Status != "passed" {
		t.Fatalf("valid update rejected: %v", err)
	}

	_, err = stepRequest{Kind: "click", Name: "x"}.step()
	wantBad(t, err, "kind must be one of tool, cdp, note")
	_, err = stepRequest{Name: "  "}.step()
	wantBad(t, err, "name is required")
	_, err = stepRequest{Name: "x", DurationMs: -1}.step()
	wantBad(t, err, "durationMs")
	_, err = stepRequest{Name: "x", StartedAt: "yesterday"}.step()
	wantBad(t, err, "RFC 3339")
	_, err = stepRequest{Name: "x", Output: json.RawMessage(`"` + strings.Repeat("o", maxStepPayload) + `"`)}.step()
	wantBad(t, err, "output is")
	_, err = stepRequest{Name: "x", ScreenshotID: "a b"}.step()
	wantBad(t, err, "screenshotId")
	st, err := stepRequest{Name: "browser_click", Input: json.RawMessage(`null`), Output: json.RawMessage(`[1]`), StartedAt: "2026-01-02T03:04:05.5Z"}.step()
	if err != nil || st.Kind != "tool" || st.Input != nil || string(st.Output) != "[1]" || st.StartedAt.Nanosecond() != 5e8 {
		t.Fatalf("valid step %+v %v", st, err)
	}

	_, err = verdictRequest{Reason: "r"}.verdict()
	wantBad(t, err, "needs passed, score or both")
	_, err = verdictRequest{Score: num(-0.1)}.verdict()
	wantBad(t, err, "score must be")
	yes := true
	if v, err := (verdictRequest{Passed: &yes, Details: json.RawMessage(`{"x":1}`)}).verdict(); err != nil || !*v.Passed {
		t.Fatalf("valid verdict rejected: %v", err)
	}
}

func TestRunExportStreamsPagesInOrder(t *testing.T) {
	run := store.Run{ID: "r1", ProjectID: "p", Status: "passed"}
	total := exportPage + 3
	calls := 0
	steps := func(after int) ([]store.Step, error) {
		calls++
		var page []store.Step
		for seq := after + 1; seq <= total && len(page) < exportPage; seq++ {
			page = append(page, store.Step{RunID: "r1", Seq: seq, Kind: "tool", Name: "n", Output: json.RawMessage(`{"ok":true}`)})
		}
		return page, nil
	}
	yes := true
	verdicts := func() ([]store.Verdict, error) { return []store.Verdict{{ID: "v1", RunID: "r1", Passed: &yes}}, nil }
	var b bytes.Buffer
	flushes := 0
	if err := writeExport(json.NewEncoder(&b), func() { flushes++ }, run, steps, verdicts); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
	if len(lines) != 1+total+1 || calls != 2 || flushes < 2 {
		t.Fatalf("%d lines, %d step pages, %d flushes", len(lines), calls, flushes)
	}
	var first, step, last map[string]any
	for i, dst := range []*map[string]any{&first, &step, &last} {
		line := lines[[]int{0, 1, len(lines) - 1}[i]]
		if err := json.Unmarshal([]byte(line), dst); err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
	}
	if first["type"] != "run" || first["id"] != "r1" || step["type"] != "step" || step["seq"] != 1.0 || last["type"] != "verdict" || last["id"] != "v1" {
		t.Fatalf("unexpected lines %v | %v | %v", first, step, last)
	}
	if !strings.Contains(lines[total], `"seq":`+"503") {
		t.Fatalf("last step line %s", lines[total])
	}
	boom := errors.New("db down")
	err := writeExport(json.NewEncoder(&b), func() {}, run, func(int) ([]store.Step, error) { return nil, boom }, verdicts)
	if !errors.Is(err, boom) {
		t.Fatalf("step error not returned: %v", err)
	}
}

func TestGraderTokenGate(t *testing.T) {
	a := &API{cfg: config.Config{PublicURL: "https://ob.example"}, signer: auth.NewSigner(strings.Repeat("k", 32))}
	called := false
	h := a.graderOrKey(func(http.ResponseWriter, *http.Request, store.Project) error { called = true; return nil })
	m := http.NewServeMux()
	m.HandleFunc("POST /v1/x/runs/{id}/verdicts", h)
	for _, target := range []string{
		"/v1/x/runs/run-1/verdicts?token=" + a.signer.GraderToken("run-2"), // another run's token
		"/v1/x/runs/run-1/verdicts?token=nope",
		"/v1/x/runs/run-1/verdicts", // neither token nor key
	} {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("POST", target, strings.NewReader(`{"passed":true}`)))
		if rec.Code != 401 || called {
			t.Errorf("%s: status %d, handler called %v", target, rec.Code, called)
		}
		var e map[string]any
		if json.Unmarshal(rec.Body.Bytes(), &e) != nil || e["statusCode"] != 401.0 {
			t.Errorf("%s: error envelope %s", target, rec.Body)
		}
	}
	u := a.graderURL("run-1")
	if u != "https://ob.example/v1/x/runs/run-1/verdicts?token="+a.signer.GraderToken("run-1") {
		t.Fatalf("grader URL %s", u)
	}
	if !a.signer.VerifyGrader("run-1", strings.TrimPrefix(u, "https://ob.example/v1/x/runs/run-1/verdicts?token=")) {
		t.Fatal("grader URL token does not verify")
	}
}

func TestRunErrMapping(t *testing.T) {
	var p problem
	if !errors.As(runErr(store.ErrRunEnded), &p) || p.code != 409 {
		t.Fatal("ended run should be 409")
	}
	wantBad(t, runErr(store.ErrInvalidCursor), "invalid cursor")
}

func TestGraderLinkExpiresAfterTheRun(t *testing.T) {
	now := time.Now()
	ended := func(ago time.Duration) store.Run { e := now.Add(-ago); return store.Run{EndedAt: &e} }
	if graderExpired(store.Run{}, now) {
		t.Fatal("a running run's grader link expired")
	}
	if graderExpired(ended(29*24*time.Hour), now) || graderExpired(ended(30*24*time.Hour), now) {
		t.Fatal("grader link expired within 30 days of the run's end")
	}
	if !graderExpired(ended(30*24*time.Hour+time.Second), now) {
		t.Fatal("grader link still works more than 30 days after the run ended")
	}
}
