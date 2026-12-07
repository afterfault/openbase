//go:build integration

// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/store"
	"github.com/google/uuid"
)

// TestCompileBench measures what compiling saves: an agent (claude -p over
// MCP) does each workflow once, the run is compiled, and the compiled
// function runs three times with no model. It needs the claude CLI signed
// in, and runs only when OPENBASE_COMPILE_BENCH names the file for the
// results table. It never uses an API key: ANTHROPIC_API_KEY is removed from
// the agent's environment.
func TestCompileBench(t *testing.T) {
	out := os.Getenv("OPENBASE_COMPILE_BENCH")
	if out == "" {
		t.Skip("set OPENBASE_COMPILE_BENCH to a file for the results")
	}
	claude, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("no claude CLI")
	}
	network := "openbase-compile-bench-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=compile", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	site := newCompileSite(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	// A public article page needs more than the tests' usual 384 MiB.
	t.Setenv("OPENBASE_TEST_SESSION_MEMORY", "1g")
	f := newStackOn(t, network)

	dir := t.TempDir()
	cfg := filepath.Join(dir, "mcp.json")
	raw, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"openbase": map[string]any{
		"type": "http", "url": f.base + "/mcp", "headers": map[string]string{"X-BB-API-Key": f.key},
	}}})
	if err := os.WriteFile(cfg, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	const how = " Use only the openbase browser tools. Start with session_create and end with session_release. Act on elements by their ref from the page outline, not by CSS selectors you make up."
	cases := []struct {
		name, task, value, check string
	}{
		{"search", "Open " + site.url + "/search, search for laptop, and tell me the names of the products found.", "desk lamp", "desk lamp one"},
		{"notes", "Open " + site.url + "/notes and save a note titled groceries.", "call the bank", "call the bank"},
		{"books", "Open " + site.url + "/books, choose the sf genre, show the books, and tell me their titles.", "fantasy", ""},
		{"wikipedia", "Open https://en.wikipedia.org/wiki/Main_Page, search for Alan Turing with the search box, open his article, read the article's main content (the main landmark) with extract, and tell me its first sentence.", "Ada Lovelace", "Lovelace"},
	}
	type row struct {
		name                         string
		agentMs, turns               int64
		in, cacheRead, cacheMade, ot int64
		cost                         float64
		steps                        string
		runs, warm                   []time.Duration
		status                       string
	}
	var rows []row
	only := os.Getenv("OPENBASE_COMPILE_BENCH_ONLY")
	for _, c := range cases {
		if only != "" && !slices.Contains(strings.Split(only, ","), c.name) {
			continue
		}
		known := map[string]bool{}
		before, _, err := f.db.Runs(t.Context(), f.project, store.RunFilter{Limit: 200})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range before {
			known[r.ID] = true
		}
		cmd := exec.CommandContext(t.Context(), claude, "-p", c.task+how, "--mcp-config", cfg, "--strict-mcp-config",
			"--output-format", "json", "--model", "opus", "--allowedTools", "mcp__openbase", "--setting-sources", "project", "--no-session-persistence")
		cmd.Dir = dir
		for _, e := range os.Environ() {
			if !strings.HasPrefix(e, "ANTHROPIC_API_KEY=") {
				cmd.Env = append(cmd.Env, e)
			}
		}
		start := time.Now()
		res, err := cmd.Output()
		wall := time.Since(start)
		if err != nil {
			t.Fatalf("%s: claude: %v\n%.2000s", c.name, err, res)
		}
		var cr struct {
			DurationMs int64   `json:"duration_ms"`
			NumTurns   int64   `json:"num_turns"`
			Cost       float64 `json:"total_cost_usd"`
			Result     string  `json:"result"`
			IsError    bool    `json:"is_error"`
			Usage      struct {
				In        int64 `json:"input_tokens"`
				CacheMade int64 `json:"cache_creation_input_tokens"`
				CacheRead int64 `json:"cache_read_input_tokens"`
				Out       int64 `json:"output_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(res, &cr); err != nil || cr.IsError {
			t.Fatalf("%s: claude answered %v\n%.2000s", c.name, err, res)
		}
		t.Logf("%s: agent %s, %d turns: %.300s", c.name, wall, cr.NumTurns, cr.Result)
		after, _, err := f.db.Runs(t.Context(), f.project, store.RunFilter{Limit: 200})
		if err != nil {
			t.Fatal(err)
		}
		var run store.Run
		for _, r := range after {
			if !known[r.ID] && r.StepCount > run.StepCount {
				run = r
			}
		}
		if run.ID == "" {
			t.Fatalf("%s: the agent's run was not recorded", c.name)
		}
		rw := row{name: c.name, agentMs: wall.Milliseconds(), turns: cr.NumTurns, in: cr.Usage.In, cacheRead: cr.Usage.CacheRead, cacheMade: cr.Usage.CacheMade, ot: cr.Usage.Out, cost: cr.Cost}
		var compiled string
		if code := compileAPI(t, f, "POST", "/v1/x/runs/"+run.ID+"/compile", map[string]any{"name": c.name}, &compiled); code != 201 {
			t.Errorf("%s: compile: %d %s", c.name, code, compiled)
			steps, _ := f.db.Steps(t.Context(), f.project, run.ID, 0, 100)
			for _, s := range steps {
				t.Logf("step %d %s in=%s out=%.1500s", s.Seq, s.Name, s.Input, s.Output)
			}
			rw.status = "not compiled"
			rows = append(rows, rw)
			continue
		}
		var fn struct {
			Manifest struct {
				Inputs struct {
					Properties map[string]json.RawMessage `json:"properties"`
				} `json:"inputs"`
				Steps []struct {
					ID, Mode, Intent string
					Locator          *struct{ Selector string } `json:"locator"`
				} `json:"steps"`
			} `json:"manifest"`
			Warnings []string `json:"warnings"`
		}
		if err := json.Unmarshal([]byte(compiled), &fn); err != nil {
			t.Fatalf("%s: %v %s", c.name, err, compiled)
		}
		if len(fn.Warnings) > 0 {
			t.Logf("%s: warnings: %s", c.name, strings.Join(fn.Warnings, "; "))
		}
		var steps []string
		for _, s := range fn.Manifest.Steps {
			line := s.Mode + ": " + s.Intent
			if s.Locator != nil {
				line += " [" + s.Locator.Selector + "]"
			}
			steps = append(steps, line)
		}
		t.Logf("%s compiled from %s (%d steps):\n%s", c.name, run.ID, run.StepCount, strings.Join(steps, "\n"))
		params := map[string]any{}
		for p := range fn.Manifest.Inputs.Properties {
			params[p] = c.value
		}
		rw.steps = strings.Join(steps, "; ")
		for range 3 {
			r, d := runCompiled(t, f, c.name, params, "none")
			rw.status = r.Status
			if r.Status != "succeeded" {
				t.Errorf("%s: compiled run %+v", c.name, r)
				break
			}
			if c.check != "" && !strings.Contains(string(r.Output), c.check) {
				t.Logf("%s: output does not mention %q: %.500s", c.name, c.check, r.Output)
			}
			rw.runs = append(rw.runs, d)
		}
		// The same in one open session: the run without the session's start.
		var sess struct{ ID string }
		if code := compileAPI(t, f, "POST", "/v1/sessions", map[string]any{}, &sess); code != 201 || sess.ID == "" {
			t.Fatalf("session: %d", code)
		}
		for range 3 {
			start := time.Now()
			var r compiledRun
			compileAPI(t, f, "POST", "/v1/x/compiled/"+c.name+"/run", map[string]any{"params": params, "repair": "none", "sessionId": sess.ID, "waitMs": 120000}, &r)
			if r.Status != "succeeded" {
				t.Errorf("%s: compiled run in a session %+v", c.name, r)
				break
			}
			rw.warm = append(rw.warm, time.Since(start))
		}
		compileAPI(t, f, "POST", "/v1/sessions/"+sess.ID, map[string]any{"status": "REQUEST_RELEASE"}, nil)
		rows = append(rows, rw)
	}
	_ = site
	var b strings.Builder
	b.WriteString("| workflow | agent wall | agent turns | agent tokens (in / cache read / cache write / out) | compiled, new session (median of 3) | compiled, open session (median of 3) | compiled tokens | speedup (new / open session) | compiled steps |\n|---|---|---|---|---|---|---|---|---|\n")
	median := func(d []time.Duration) time.Duration {
		if len(d) == 0 {
			return 0
		}
		s := slices.Clone(d)
		slices.Sort(s)
		return s[len(s)/2]
	}
	speed := func(agentMs int64, d time.Duration) string {
		if d <= 0 {
			return "-"
		}
		return fmt.Sprintf("%.1fx", float64(agentMs)/float64(d.Milliseconds()+1))
	}
	for _, r := range rows {
		cold, warm := median(r.runs), median(r.warm)
		fmt.Fprintf(&b, "| %s | %.1f s | %d | %d / %d / %d / %d ($%.3f) | %s (%s) | %s | 0 | %s / %s | %s |\n", r.name, float64(r.agentMs)/1000, r.turns, r.in, r.cacheRead, r.cacheMade, r.ot, r.cost,
			cold.Round(time.Millisecond), r.status, warm.Round(time.Millisecond), speed(r.agentMs, cold), speed(r.agentMs, warm), r.steps)
	}
	t.Log("\n" + b.String())
	if err := os.WriteFile(out, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}
