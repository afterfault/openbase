// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func TestRunLifecycle(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	key, _ := auth.NewAPIKey()
	if err := s.Bootstrap(ctx, auth.Digest(key), 4); err != nil {
		t.Fatal(err)
	}
	p, err := s.Authenticate(ctx, auth.Digest(key))
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateProject(ctx, "other", 1)
	if err != nil {
		t.Fatal(err)
	}
	sess, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}

	usd := 0.25
	r, err := s.CreateRun(ctx, store.Run{ProjectID: p.ID, SessionID: sess.ID, Task: "book a flight", Model: "m1",
		Metadata: json.RawMessage(`{"suite":"smoke"}`), Cost: &store.Cost{USD: &usd}})
	if err != nil {
		t.Fatal(err)
	}
	if r.ID == "" || r.Status != store.RunRunning || r.Source != "api" || r.EndedAt != nil || r.SessionID != sess.ID || r.Cost == nil || *r.Cost.USD != usd {
		t.Fatalf("created run %+v", r)
	}
	if _, err := s.Run(ctx, other, r.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("run visible to another project: %v", err)
	}
	if got, err := s.LookupRun(ctx, r.ID); err != nil || got.ProjectID != p.ID {
		t.Fatalf("lookup %+v %v", got, err)
	}

	// Concurrent steps get unique, gapless sequence numbers.
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Go(func() {
			_, err := s.AddStep(ctx, p.ID, r.ID, store.Step{Kind: "tool", Name: fmt.Sprintf("click-%d", i), DurationMs: int64(i),
				Input: json.RawMessage(`{"selector":"#go"}`), Output: json.RawMessage(`"ok"`)})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	last, err := s.AddStep(ctx, p.ID, r.ID, store.Step{Kind: "cdp", Name: "Page.navigate", SessionID: "elsewhere", StartedAt: at, Error: "net::ERR", ScreenshotID: "shot-1"})
	if err != nil || last.Seq != n+1 || !last.StartedAt.Equal(at) || last.SessionID != "elsewhere" || last.ScreenshotID != "shot-1" {
		t.Fatalf("explicit step %+v %v", last, err)
	}
	if _, err := s.AddStep(ctx, other, r.ID, store.Step{Kind: "note", Name: "x"}); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("step on another project's run: %v", err)
	}
	page1, err := s.Steps(ctx, p.ID, r.ID, 0, 15)
	if err != nil || len(page1) != 15 {
		t.Fatalf("page1 %d %v", len(page1), err)
	}
	page2, err := s.Steps(ctx, p.ID, r.ID, page1[14].Seq, 15)
	if err != nil || len(page2) != n+1-15 {
		t.Fatalf("page2 %d %v", len(page2), err)
	}
	for i, st := range append(page1, page2...) {
		if st.Seq != i+1 {
			t.Fatalf("step %d has seq %d", i, st.Seq)
		}
		if st.Seq <= n && (st.SessionID != sess.ID || string(st.Input) != `{"selector":"#go"}` || string(st.Output) != `"ok"`) {
			t.Fatalf("step did not inherit session or keep its payload: %+v", st)
		}
	}
	if _, err := s.Steps(ctx, other, r.ID, 0, 10); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("steps of another project's run: %v", err)
	}

	passed := store.RunPassed
	outcome := "booked"
	score := 0.9
	ended, err := s.UpdateRun(ctx, p.ID, r.ID, store.RunUpdate{Status: &passed, Outcome: &outcome, Score: &score})
	if err != nil || ended.Status != passed || ended.EndedAt == nil || ended.Outcome != outcome || *ended.Score != score || ended.StepCount != n+1 || ended.Cost == nil {
		t.Fatalf("ended %+v %v", ended, err)
	}
	failed := store.RunFailed
	if _, err := s.UpdateRun(ctx, p.ID, r.ID, store.RunUpdate{Status: &failed}); !errors.Is(err, store.ErrRunEnded) {
		t.Fatalf("ended twice: %v", err)
	}
	if _, err := s.AddStep(ctx, p.ID, r.ID, store.Step{Kind: "note", Name: "late"}); !errors.Is(err, store.ErrRunEnded) {
		t.Fatalf("step after end: %v", err)
	}
	if _, err := s.UpdateRun(ctx, other, r.ID, store.RunUpdate{Outcome: &outcome}); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("update from another project: %v", err)
	}
	tokens := int64(1200)
	detach := ""
	late, err := s.UpdateRun(ctx, p.ID, r.ID, store.RunUpdate{Cost: &store.Cost{InputTokens: &tokens}, Metadata: json.RawMessage(`{"b":2}`), SessionID: &detach})
	if err != nil || late.Cost == nil || late.Cost.USD != nil || *late.Cost.InputTokens != tokens || late.SessionID != "" || !late.EndedAt.Equal(*ended.EndedAt) || late.Status != passed {
		t.Fatalf("late update %+v %v", late, err)
	}

	yes := true
	v, err := s.AddVerdict(ctx, p.ID, r.ID, store.Verdict{Grader: "judge", Passed: &yes, Score: &score, Reason: "looks right", Details: json.RawMessage(`{"k":[1]}`)})
	if err != nil || v.ID == "" || v.RunID != r.ID || !*v.Passed || string(v.Details) != `{"k":[1]}` {
		t.Fatalf("verdict %+v %v", v, err)
	}
	if _, err := s.AddVerdict(ctx, other, r.ID, store.Verdict{}); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("verdict through another project: %v", err)
	}
	vs, err := s.Verdicts(ctx, p.ID, r.ID)
	if err != nil || len(vs) != 1 || vs[0].ID != v.ID {
		t.Fatalf("verdicts %+v %v", vs, err)
	}
}

func TestRunListing(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	p, err := s.CreateProject(ctx, "runs", 2)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := s.CreateProject(ctx, "other", 1)
	sess, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range 7 {
		r := store.Run{ProjectID: p, Source: "mcp", Task: fmt.Sprint(i)}
		if i%2 == 0 {
			r.SessionID = sess.ID
		}
		created, err := s.CreateRun(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, created.ID)
	}
	if _, err := s.CreateRun(ctx, store.Run{ProjectID: other, SessionID: sess.ID}); err != nil {
		t.Fatal(err)
	}
	aborted := store.RunAborted
	if _, err := s.UpdateRun(ctx, p, ids[1], store.RunUpdate{Status: &aborted}); err != nil {
		t.Fatal(err)
	}
	var got []string
	cursor := ""
	for pages := 0; ; pages++ {
		list, next, err := s.Runs(ctx, p, store.RunFilter{Limit: 3, Cursor: cursor})
		if err != nil || pages > 3 {
			t.Fatalf("page %d: %v", pages, err)
		}
		for _, r := range list {
			got = append(got, r.ID)
		}
		if next == "" {
			break
		}
		cursor = next
	}
	if len(got) != 7 {
		t.Fatalf("listed %d runs", len(got))
	}
	for i := range got {
		if got[i] != ids[6-i] {
			t.Fatalf("not newest first: %v vs %v", got, ids)
		}
	}
	bySession, next, err := s.Runs(ctx, p, store.RunFilter{SessionID: sess.ID})
	if err != nil || len(bySession) != 4 || next != "" {
		t.Fatalf("by session %d %q %v", len(bySession), next, err)
	}
	byStatus, _, err := s.Runs(ctx, p, store.RunFilter{Status: store.RunAborted})
	if err != nil || len(byStatus) != 1 || byStatus[0].ID != ids[1] || byStatus[0].Source != "mcp" {
		t.Fatalf("by status %+v %v", byStatus, err)
	}
	if _, _, err := s.Runs(ctx, other, store.RunFilter{Cursor: ids[0]}); !errors.Is(err, store.ErrInvalidCursor) {
		t.Fatalf("foreign cursor: %v", err)
	}
}

func TestAbandonRuns(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	p, err := s.CreateProject(ctx, "sweep", 1)
	if err != nil {
		t.Fatal(err)
	}
	stale, _ := s.CreateRun(ctx, store.Run{ProjectID: p, Source: "mcp", Task: "stale"})
	staleAPI, _ := s.CreateRun(ctx, store.Run{ProjectID: p, Source: "api", Task: "stale api"})
	ended, _ := s.CreateRun(ctx, store.Run{ProjectID: p, Source: "mcp", Task: "ended"})
	done := store.RunPassed
	if _, err := s.UpdateRun(ctx, p, ended.ID, store.RunUpdate{Status: &done}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	idleSince := time.Now()
	time.Sleep(100 * time.Millisecond)
	fresh, _ := s.CreateRun(ctx, store.Run{ProjectID: p, Source: "mcp", Task: "fresh"})
	n, err := s.AbandonRuns(ctx, "mcp", idleSince)
	if err != nil || n != 1 {
		t.Fatalf("abandoned %d, %v; want 1", n, err)
	}
	got, _ := s.Run(ctx, p, stale.ID)
	if got.Status != store.RunAborted || got.EndedAt == nil || got.Outcome != "abandoned: no activity" {
		t.Fatalf("stale run after sweep: %+v", got)
	}
	for id, want := range map[string]string{staleAPI.ID: store.RunRunning, fresh.ID: store.RunRunning, ended.ID: store.RunPassed} {
		if r, _ := s.Run(ctx, p, id); r.Status != want {
			t.Fatalf("run %s is %s, want %s", id, r.Status, want)
		}
	}
	if _, err := s.AddStep(ctx, p, stale.ID, store.Step{Kind: "note", Name: "late"}); !errors.Is(err, store.ErrRunEnded) {
		t.Fatalf("step on an abandoned run: %v", err)
	}
}
