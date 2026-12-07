// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/store"
)

type runStartIn struct {
	Task        string         `json:"task" jsonschema:"what the agent is trying to do"`
	Model       string         `json:"model,omitempty" jsonschema:"model doing the task, like claude-opus-5-5"`
	Metadata    map[string]any `json:"metadata,omitempty"`
	Screenshots *bool          `json:"screenshots,omitempty" jsonschema:"screenshot the page after each browser step (default true)"`
	Compile     bool           `json:"compile,omitempty" jsonschema:"record the page's calls with their values, so the run can be compiled into a function that makes them directly (default false: only each call's method, path and field types are kept)"`
}

type runEndIn struct {
	Status       string         `json:"status,omitempty" jsonschema:"passed, failed, error, aborted or completed (default completed)"`
	Outcome      string         `json:"outcome,omitempty" jsonschema:"what happened, in a sentence"`
	Score        *float64       `json:"score,omitempty" jsonschema:"0 to 1"`
	CostUSD      *float64       `json:"costUsd,omitempty"`
	InputTokens  *int64         `json:"inputTokens,omitempty"`
	OutputTokens *int64         `json:"outputTokens,omitempty"`
	Metadata     map[string]any `json:"metadata,omitempty"`
}

func (s *Server) runTools() {
	add(s, &sdk.Tool{Name: "run_start", Description: "Start an eval run for a task. Every later tool call on this connection is recorded as a step of it (with a screenshot after page steps), shown next to the session recording in the dashboard. Without run_start, calls go into an automatic run. compile=true also records the page's calls with their values, so compile_run can turn the run into a function that makes them directly."},
		func(ctx context.Context, k *call, in runStartIn) (result, error) {
			if strings.TrimSpace(in.Task) == "" {
				return result{}, errors.New("task is required")
			}
			var meta json.RawMessage
			m := map[string]any{}
			for key, v := range in.Metadata {
				m[key] = v
			}
			if k.c.client != "" {
				m["client"] = k.c.client
			}
			meta, _ = json.Marshal(m)
			// The lock spans ending the previous run and starting this one, as
			// in ensureRun, so concurrent calls cannot leave a run orphaned.
			k.c.mu.Lock()
			defer k.c.mu.Unlock()
			prev, session := k.c.run, k.c.session
			if prev != "" {
				status := store.RunCompleted
				if _, err := s.d.DB.UpdateRun(ctx, k.project.ID, prev, store.RunUpdate{Status: &status}); err != nil && !errors.Is(err, store.ErrRunEnded) {
					return result{}, err
				}
				k.c.run = ""
			}
			r, err := s.d.DB.CreateRun(ctx, store.Run{ProjectID: k.project.ID, SessionID: session, Source: "mcp", Task: in.Task, Model: in.Model, Metadata: meta})
			if err != nil {
				return result{}, err
			}
			k.c.run = r.ID
			k.c.shots = in.Screenshots == nil || *in.Screenshots
			k.c.compile = in.Compile
			if err := k.c.saved(s.d.DB.SetMCPRun(ctx, k.c.id, r.ID, k.c.shots, k.c.compile)); err != nil {
				return result{}, err
			}
			text := fmt.Sprintf("run %s started; tool calls are recorded as its steps. End it with run_end.", r.ID)
			if prev != "" {
				text += fmt.Sprintf(" (run %s, started earlier on this MCP connection, ended; every connection has its own current run, so callers sharing one connection share it)", prev)
			}
			return result{text: text}, nil
		})

	add(s, &sdk.Tool{Name: "run_end", Description: "End the current eval run with a status, outcome and score. Returns the link an external grader posts verdicts to."},
		func(ctx context.Context, k *call, in runEndIn) (result, error) {
			k.c.mu.Lock()
			id := k.c.run
			k.c.mu.Unlock()
			if id == "" {
				return result{}, errors.New("no run is active; start one with run_start")
			}
			status := in.Status
			if status == "" {
				status = store.RunCompleted
			}
			switch status {
			case store.RunCompleted, store.RunPassed, store.RunFailed, store.RunError, store.RunAborted:
			default:
				return result{}, errors.New("status must be passed, failed, error, aborted or completed")
			}
			if in.Score != nil && (*in.Score < 0 || *in.Score > 1) {
				return result{}, errors.New("score must be between 0 and 1")
			}
			u := store.RunUpdate{Status: &status, Score: in.Score}
			if in.Outcome != "" {
				u.Outcome = &in.Outcome
			}
			if in.CostUSD != nil || in.InputTokens != nil || in.OutputTokens != nil {
				u.Cost = &store.Cost{USD: in.CostUSD, InputTokens: in.InputTokens, OutputTokens: in.OutputTokens}
			}
			if in.Metadata != nil {
				u.Metadata, _ = json.Marshal(in.Metadata)
			}
			r, err := s.d.DB.UpdateRun(ctx, k.project.ID, id, u)
			k.c.mu.Lock()
			if k.c.run == id {
				k.c.run, k.c.compile = "", false
				_ = k.c.saved(s.d.DB.ClearMCPRun(ctx, k.c.id, id))
			}
			k.c.mu.Unlock()
			if err != nil {
				return result{}, err
			}
			text := fmt.Sprintf("run %s %s with %d step(s)\ngrader verdicts: POST %s\nexport: GET %s/v1/x/runs/%s/export (JSONL, with your API key)",
				r.ID, r.Status, r.StepCount, s.d.API.GraderURL(r.ID), s.d.Config.PublicURL, r.ID)
			if r.SessionID != "" {
				text += "\ndashboard: " + s.d.API.DashboardURL(r.ProjectID, r.SessionID)
			}
			return result{text: text}, nil
		})

	add(s, &sdk.Tool{Name: "run_info", Description: "Show the current eval run and its step count.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, _ struct{}) (result, error) {
			k.c.mu.Lock()
			id := k.c.run
			k.c.mu.Unlock()
			if id == "" {
				return textf("no run yet; the next recorded tool call starts one, or call run_start"), nil
			}
			r, err := s.d.DB.Run(ctx, k.project.ID, id)
			if err != nil {
				return result{}, err
			}
			return textf("run %s %s, task %q, %d step(s)", r.ID, r.Status, r.Task, r.StepCount), nil
		})
}
