// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/compile"
	"github.com/afterfault/openbase/internal/store"
)

type compileIn struct {
	RunID string `json:"runId,omitempty" jsonschema:"the run to compile (default: this connection's current run)"`
	Name  string `json:"name,omitempty" jsonschema:"the function's name: lowercase letters, digits, - and _ (default: from the run's task)"`
}

type runFnIn struct {
	Function  string         `json:"function" jsonschema:"compiled function id or name"`
	Params    map[string]any `json:"params,omitempty" jsonschema:"the function's inputs"`
	Version   int            `json:"version,omitempty" jsonschema:"a version to run (default the latest)"`
	SessionID string         `json:"sessionId,omitempty" jsonschema:"run in this open session (default: a new session, released after)"`
	Repair    string         `json:"repair,omitempty" jsonschema:"who repairs a step that stops working: caller (default: the run pauses and you answer with repair_step), command (the server's repair command) or none"`
	Hold      bool           `json:"hold,omitempty" jsonschema:"start the new session holding state-changing requests for approval, so steps that change data may be repaired"`
	WaitMs    int            `json:"waitMs,omitempty" jsonschema:"how long to wait for the run to end or pause (default 60000)"`
}

type repairIn struct {
	RunID    string            `json:"runId" jsonschema:"the paused run"`
	Selector string            `json:"selector,omitempty" jsonschema:"for a locator repair: a selector that finds the step's element now (role=button[name=\"Save\"][exact], text=\"Sign in\", input[placeholder=\"Search\"]); no CSS classes"`
	Map      map[string]string `json:"map,omitempty" jsonschema:"for a shape repair: output field path to the path in the new answer that holds it"`
	Abort    bool              `json:"abort,omitempty" jsonschema:"give up: the run fails"`
	WaitMs   int               `json:"waitMs,omitempty"`
}

// compileTools compile recorded runs into functions and run them
// (docs/compile.md). They need the server.
func (s *Server) compileTools() {
	if s.d.Compile == nil || s.local != nil {
		return
	}
	add(s, &sdk.Tool{Name: "compile_run", Description: "Compile a recorded run (by default this connection's) into a compiled function: a typed, parameterized program that repeats the workflow with no model, using durable locators (role, name, label, text) and, where a step's effect is one API call, that call made from the page. Values you typed or chose become inputs; the answer becomes the output. Run it with run_function."},
		func(ctx context.Context, k *call, in compileIn) (result, error) {
			id := in.RunID
			if id == "" {
				k.c.mu.Lock()
				id = k.c.run
				k.c.mu.Unlock()
			}
			if id == "" {
				return result{}, errors.New("no run to compile: pass runId, or record one first (every tool call of this connection is a step of its run)")
			}
			c, err := s.d.Compile.Compile(ctx, k.project, id, in.Name)
			if err != nil {
				return result{}, err
			}
			return result{text: compiledText(c)}, nil
		})
	add(s, &sdk.Tool{Name: "run_function", Description: "Run a compiled function with its inputs. It runs without a model; when a step stops working it pauses and the result shows that one step's intent, its old selector and the page now: answer with repair_step. A repair that works becomes the function's next version."},
		func(ctx context.Context, k *call, in runFnIn) (result, error) {
			if in.Function == "" {
				return result{}, errors.New("function is required")
			}
			r, err := s.d.Compile.Run(ctx, k.project, in.Function, compile.RunOptions{Params: in.Params, Version: in.Version, SessionID: in.SessionID, Repair: in.Repair, Hold: in.Hold, WaitMs: in.WaitMs})
			if err != nil {
				return result{}, err
			}
			return result{text: runText(r)}, nil
		})
	add(s, &sdk.Tool{Name: "repair_step", Description: "Answer a paused compiled-function run: a selector for a step whose element is not found, a field map for an answer whose shape changed, or abort. The run retries that step only, checks the result, and goes on."},
		func(ctx context.Context, k *call, in repairIn) (result, error) {
			wait := time.Minute
			if in.WaitMs > 0 {
				wait = min(time.Duration(in.WaitMs)*time.Millisecond, 5*time.Minute)
			}
			r, err := s.d.Compile.Answer(ctx, k.project, in.RunID, compile.Fix{Selector: in.Selector, Map: in.Map, Abort: in.Abort}, wait)
			if err != nil {
				return result{}, err
			}
			return result{text: runText(r)}, nil
		})
}

func compiledText(c compile.Compiled) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "compiled %s (id %s, version %d) for %s\n", c.Name, c.ID, c.Manifest.Version, c.Origin)
	in, _ := json.Marshal(c.Manifest.Inputs)
	fmt.Fprintf(&sb, "inputs: %s\n", in)
	out, _ := json.Marshal(c.Manifest.Output)
	fmt.Fprintf(&sb, "output: %s\nsteps:\n", clip(string(out), 1000))
	for _, st := range c.Manifest.Steps {
		fmt.Fprintf(&sb, "- %s %s: %s\n", st.ID, st.Mode, st.Intent)
	}
	for _, w := range c.Warnings {
		fmt.Fprintf(&sb, "note: %s\n", w)
	}
	return sb.String()
}

func runText(r store.CompiledRun) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "run %s: %s (version %d)\n", r.ID, r.Status, r.Version)
	switch r.Status {
	case store.CompiledPaused:
		var n compile.Need
		_ = json.Unmarshal(r.Need, &n)
		fmt.Fprintf(&sb, "paused at %s: %s\nproblem: %s\n", n.Step, n.Intent, n.Problem)
		if n.Selector != "" {
			fmt.Fprintf(&sb, "old selector: %s\n", n.Selector)
		}
		if len(n.Expected) > 0 {
			fmt.Fprintf(&sb, "expected fields: %s\nfields now: %s\n", strings.Join(n.Expected, ", "), strings.Join(n.Got, ", "))
		}
		if n.Snapshot != "" {
			fmt.Fprintf(&sb, "page now:\n%s\n", n.Snapshot)
		}
		fmt.Fprintf(&sb, "answer with repair_step runId=%s: %s\n", r.ID, n.Answer)
	case store.CompiledSucceeded:
		if r.Promoted > 0 {
			fmt.Fprintf(&sb, "repaired; promoted version %d\n", r.Promoted)
		}
		if r.Candidate > 0 {
			fmt.Fprintf(&sb, "repaired by the server's repair command; kept as candidate version %d: runs keep using the current version until it is promoted (POST /v1/x/compiled/%s/versions/%d/promote, or openbase compiled promote ID --version N)\n", r.Candidate, r.FunctionID, r.Candidate)
		}
		if r.Error != "" {
			fmt.Fprintf(&sb, "note: %s\n", r.Error)
		}
		fmt.Fprintf(&sb, "output: %s\n", clip(string(r.Output), 20000))
	case store.CompiledFailed:
		fmt.Fprintf(&sb, "error: %s\n", r.Error)
	case store.CompiledRunning:
		fmt.Fprintf(&sb, "still running: call repair_step only when it pauses; read it again with run_function's runId via GET /v1/x/compiled-runs/%s\n", r.ID)
	}
	return sb.String()
}
