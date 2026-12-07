//go:build integration

// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/mcp"
)

// The same header and navigation on both pages, so the review page shows
// them as "same as before"; 40 sizes, so the marker's option is past the
// options the one-line select lists.
const valuesChrome = `<header><a href="/">Shop</a></header><nav><a href="/a">Alpha</a> <a href="/b">Beta</a> <a href="/c">Gamma</a></nav>`

func valuesSizes() string {
	var b strings.Builder
	for i := 1; i <= 40; i++ {
		label := fmt.Sprintf("Size %d", i)
		if i == 35 {
			label = "zq7selectmark"
		}
		fmt.Fprintf(&b, "<option>%s</option>", label)
	}
	return b.String()
}

var valuesForm = `<!doctype html><title>Order</title>` + valuesChrome + `<main><h1>Order</h1>
<label>Name <input id=name></label>
<search><label>Find <input id=q type=search></label></search>
<label>Size <select id=size>` + valuesSizes() + `</select></label>
<button id=go onclick="const g=(i)=>document.getElementById(i).value;sessionStorage.v=JSON.stringify([g('name'),g('q'),g('size')]);location.href='/review'">Review</button></main>`

var valuesReview = `<!doctype html><title>Review</title>` + valuesChrome + `<main><h1>Review</h1>
<label>Name <input id=name></label>
<search><label>Find <input id=q type=search></label></search>
<label>Size <select id=size>` + valuesSizes() + `</select></label>
<button>Confirm</button></main>
<script>const v=JSON.parse(sessionStorage.v||'[]');['name','q','size'].forEach((id,i)=>document.getElementById(id).value=v[i]||'')</script>`

// TestMCPCoreKeepsNoFieldValues: in the core profile, values typed into a
// textbox and a search box and picked in a select show in the compact
// lines, the one-line select, the new page returned after a click and next
// to the landmarks it shows as before, and none of them is in the run's
// stored steps. Tools and parameters the core profile does not list still
// answer by name, on the HTTP endpoint and through the stdio bridge.
func TestMCPCoreKeepsNoFieldValues(t *testing.T) {
	network := "openbase-values-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=values", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(gw, "0"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/review":
			_, _ = w.Write([]byte(valuesReview))
		default:
			_, _ = w.Write([]byte(valuesForm))
		}
	}), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	site := "http://" + ln.Addr().String()
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	f := newStackOn(t, network)

	cs, err := connectProfile(t, f, "core")
	if err != nil {
		t.Fatal(err)
	}
	a := agent{t, cs}
	// run_start is not listed in the core profile; it answers by name.
	run, _ := a.call("run_start", map[string]any{"task": "order", "model": "integration-test"})
	runID := regexp.MustCompile(`run ([0-9a-f-]{36})`).FindStringSubmatch(run)[1]
	created, _ := a.call("session_create", nil)
	sid := sessionPattern.FindStringSubmatch(created)[1]
	a.call("navigate", map[string]any{"url": site + "/order"})
	a.call("snapshot", nil)
	var live strings.Builder
	for _, step := range []struct {
		tool string
		args map[string]any
	}{
		{"fill", map[string]any{"selector": "#name", "value": "zq7textmark"}},
		{"type", map[string]any{"selector": "#q", "text": "zq7searchmark"}},
		{"select_option", map[string]any{"selector": "#size", "values": []string{"zq7selectmark"}}},
		{"click", map[string]any{"selector": "#go"}},
	} {
		out, _ := a.call(step.tool, step.args)
		fmt.Fprintf(&live, "%s:\n%s\n", step.tool, out)
	}
	// Parameters the core profile does not list still answer: the tree
	// view (compact: false, also with the typed values), a size limit, a
	// timeout.
	if tree, _ := a.call("snapshot", map[string]any{"compact": false, "maxChars": 20000}); !strings.Contains(tree, "[ref=") {
		t.Errorf("snapshot compact: false gave the compact view:\n%s", tree)
	}
	a.call("click", map[string]any{"selector": "button", "timeoutMs": 5000, "observe": "none"})

	// The stdio bridge with its default (core) profile lists the core
	// tools and forwards the rest, and hidden parameters, by name.
	bin := filepath.Join(t.TempDir(), "openbase")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "./cmd/openbase").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	cmd := exec.CommandContext(t.Context(), bin, "mcp")
	cmd.Env = append(os.Environ(), "OPENBASE_URL="+f.base, "OPENBASE_API_KEY="+f.key, "OPENBASE_MCP_PROFILE=")
	bs, err := sdk.NewClient(&sdk.Implementation{Name: "integration-stdio", Version: "1"}, nil).Connect(t.Context(), &sdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bs.Close() }()
	list, err := bs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, tool := range list.Tools {
		listed[tool.Name] = true
	}
	if !listed["navigate"] || listed["sessions_list"] || len(list.Tools) > len(mcp.CoreTools)+1 {
		t.Errorf("the bridge's default list is not the core profile: %d tools", len(list.Tools))
	}
	s := agent{t, bs}
	if out, _ := s.call("sessions_list", map[string]any{"all": true}); !strings.Contains(out, sid) {
		t.Errorf("sessions_list through the bridge: %s", out)
	}
	s.call("session_use", map[string]any{"sessionId": sid, "force": true})
	if tree, _ := s.call("snapshot", map[string]any{"compact": false}); !strings.Contains(tree, "[ref=") {
		t.Errorf("snapshot compact: false through the bridge:\n%s", tree)
	}
	a.call("session_use", map[string]any{"sessionId": sid, "force": true})
	a.call("session_release", nil)
	got := live.String()
	t.Logf("results:\n%s", got)
	// The shapes the steps must not keep values from were all returned.
	for _, want := range []string{"new page", "same as before", " options: ", `= "zq7textmark"`, `= "zq7searchmark"`, `= "zq7selectmark" options: `} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in the results", want)
		}
	}

	steps, err := f.db.Steps(t.Context(), f.project, runID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) < 7 {
		t.Fatalf("%d steps stored", len(steps))
	}
	var whole strings.Builder
	for _, s := range steps {
		fmt.Fprintf(&whole, "%s %s %s %s\n", s.Name, s.Input, s.Output, s.Error)
	}
	if i := strings.Index(whole.String(), "zq7"); i >= 0 {
		t.Errorf("a step kept a typed value: ...%s...", whole.String()[max(0, i-200):min(whole.Len(), i+60)])
	}
}
