//go:build integration

// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// TestCompileReview attacks compiled functions where they meet the rest of
// the server: what a recording keeps, who may run the repair command and
// where, what hold asks for, and runs whose server stopped. Each check
// reports on its own, so a run shows every failure.
func TestCompileReview(t *testing.T) {
	network := "openbase-compile-review-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=compile", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	site := newCompileSite(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	repairer := filepath.Join(t.TempDir(), "repair.sh")
	script := "#!/bin/sh\ncat > /dev/null\n{ pwd; ls -A; } > \"$0.pwd\"\necho '{\"abort\": true}'\n"
	if err := os.WriteFile(repairer, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBASE_COMPILE_REPAIR_COMMAND", repairer)
	f := newStackOn(t, network)

	// A recording made without asking for compile capture keeps no value
	// the page sent in its capture: not the search typed, nor the values
	// the page put in its call's query itself. No other part of a step
	// keeps the typed search either: its input, nor the change report in
	// its output, which shows the field's new value.
	recordAs := func(key, name string, steps func(a agent)) {
		a := connectHTTP(t, f, key)
		a.call("session_create", map[string]any{})
		steps(a)
		a.call("compile_run", map[string]any{"name": name})
		a.call("session_release", map[string]any{})
	}
	recordAs(f.key, "search", func(a agent) {
		a.call("navigate", map[string]any{"url": site.url + "/search"})
		a.call("type", map[string]any{"selector": "#q-8f3a9c2b1d7e", "text": "zebrafish"})
		a.call("click", map[string]any{"selector": ".css-1x2y3z"})
		a.call("wait_for", map[string]any{"text": "results"})
	})
	if fn, err := f.db.CompiledFn(t.Context(), f.project, "search"); err != nil {
		t.Error(err)
	} else if steps, err := f.db.Steps(t.Context(), f.project, fn.SourceRun, 0, 100); err != nil {
		t.Error(err)
	} else {
		var stored, whole strings.Builder
		for _, s := range steps {
			var out struct{ Capture json.RawMessage }
			if json.Unmarshal(s.Output, &out) == nil {
				stored.Write(out.Capture)
			}
			fmt.Fprintf(&whole, "%s %s %s %s\n", s.Name, s.Input, s.Output, s.Error)
		}
		if i := strings.Index(whole.String(), "zebrafish"); i >= 0 {
			t.Errorf("a step kept the typed search: ...%s...", whole.String()[max(0, i-160):min(whole.Len(), i+40)])
		}
		// The page adds page=1 to the query itself: a value nobody typed,
		// which a template keeps as it is.
		for _, v := range []string{"zebrafish", "page=1", "{{t1}}"} {
			if i := strings.Index(stored.String(), v); i >= 0 {
				t.Errorf("M2: a run recorded without compile capture stored the call's query (%s): ...%s...", v, stored.String()[max(0, i-120):min(stored.Len(), i+40)])
			}
		}
		if !strings.Contains(stored.String(), "/api/search") {
			t.Errorf("M2: the capture lost the call's shape too: %s", stored.String())
		}
	}

	pricing := func(a agent) {
		a.call("navigate", map[string]any{"url": site.url + "/docs"})
		a.call("click", map[string]any{"selector": "a.sc-bdVaJa"})
		a.call("extract", map[string]any{"selector": "main", "format": "text"})
	}
	recordAs(f.key, "pricing", pricing)
	recordAs(f.otherKey, "pricing", pricing)
	site.renamed.Store(true)

	// The repair command runs for the projects the operator lists, in an
	// empty directory of its own.
	f.stop()
	t.Setenv("OPENBASE_COMPILE_REPAIR_PROJECTS", f.project)
	f.start(t)
	var r compiledRun
	var bad struct{ Message string }
	if code := compileAPIAs(t, f, f.otherKey, "POST", "/v1/x/compiled/pricing/run", map[string]any{"repair": "command", "waitMs": 120000}, &r); code != http.StatusBadRequest {
		t.Errorf("S6: a project the operator did not list ran the repair command: %d %+v", code, r)
	}
	_ = os.Remove(repairer + ".pwd")
	compileAPI(t, f, "POST", "/v1/x/compiled/pricing/run", map[string]any{"repair": "command", "waitMs": 120000}, &r)
	ran, err := os.ReadFile(repairer + ".pwd")
	switch dir := strings.Fields(string(ran)); {
	case err != nil:
		t.Errorf("S6: the repair command did not run: %v (run %+v)", err, r)
	case len(dir) != 1 || !strings.Contains(dir[0], "openbase-repair-"):
		t.Errorf("S6: the repair command ran in the server's directory, with its files: %q", ran)
	default:
		if _, err := os.Stat(dir[0]); !os.IsNotExist(err) {
			t.Errorf("S6: the repair command's directory was left behind: %v", err)
		}
	}

	// hold:true with a session that does not hold state-changing requests
	// is refused, not run without the hold.
	var sess struct{ ID string }
	if code := compileAPI(t, f, "POST", "/v1/sessions", map[string]any{}, &sess); code >= 300 || sess.ID == "" {
		t.Fatalf("create session: %d", code)
	}
	code := compileAPI(t, f, "POST", "/v1/x/compiled/pricing/run", map[string]any{"sessionId": sess.ID, "hold": true, "repair": "none", "waitMs": 60000}, &bad)
	if code != http.StatusBadRequest || !strings.Contains(bad.Message, "hold") {
		t.Errorf("S8: hold with a session that does not hold answered %d %s", code, bad.Message)
	}
	// A session with owned tabs is refused: the run drives whichever tab
	// is active, which may be another owner's.
	var tabs struct{ Tabs []struct{ PageID string } }
	if code := compileAPI(t, f, "GET", "/v1/x/sessions/"+sess.ID+"/tabs", nil, &tabs); code != http.StatusOK || len(tabs.Tabs) == 0 {
		t.Fatalf("tabs: %d %+v", code, tabs)
	}
	compileAPI(t, f, "POST", "/v1/x/sessions/"+sess.ID+"/tabs/"+tabs.Tabs[0].PageID+"/owner", map[string]any{"owner": "human"}, nil)
	code = compileAPI(t, f, "POST", "/v1/x/compiled/pricing/run", map[string]any{"sessionId": sess.ID, "repair": "none", "waitMs": 60000}, &bad)
	if code != http.StatusBadRequest || !strings.Contains(bad.Message, "tab_owned") {
		t.Errorf("a compiled run on a session with owned tabs answered %d %s", code, bad.Message)
	}
	compileAPI(t, f, "POST", "/v1/sessions/"+sess.ID, map[string]any{"status": "REQUEST_RELEASE"}, nil)

	// A run whose server stopped is failed by the next server to start; a
	// run another server still touches is left alone.
	pfn, err := f.db.CompiledFn(t.Context(), f.project, "pricing")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	var stale, live string
	if err := conn.QueryRow(t.Context(), "INSERT INTO compiled_runs(project_id,function_id,version,status,updated_at) VALUES($1,$2,1,'running',now()-interval '1 hour') RETURNING id", f.project, pfn.ID).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(t.Context(), "INSERT INTO compiled_runs(project_id,function_id,version,status) VALUES($1,$2,1,'paused') RETURNING id", f.project, pfn.ID).Scan(&live); err != nil {
		t.Fatal(err)
	}
	f.stop()
	f.start(t)
	var st compiledRun
	for deadline := time.Now().Add(20 * time.Second); ; {
		compileAPI(t, f, "GET", "/v1/x/compiled-runs/"+stale, nil, &st)
		if st.Status == "failed" || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if st.Status != "failed" || !strings.Contains(st.Error, "stopped") {
		t.Errorf("S5: a run whose server stopped is still %s after a restart and 20 s", st.Status)
	}
	compileAPI(t, f, "GET", "/v1/x/compiled-runs/"+live, nil, &st)
	if st.Status != "paused" {
		t.Errorf("S5: a run another server runs became %s", st.Status)
	}
	if _, err := conn.Exec(t.Context(), "DELETE FROM compiled_runs WHERE id=ANY($1)", []string{stale, live}); err != nil {
		t.Error(err)
	}
}
