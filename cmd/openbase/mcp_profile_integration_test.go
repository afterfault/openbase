//go:build integration

// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/mcp"
)

const profilePage = `<!doctype html><title>Laptops</title><main><h1>Laptops</h1><p id=count>3 results</p><ul>
<li><a class=item href="/p/1">Laptop one</a> <span class=price>$499</span></li>
<li><a class=item href="/p/2">Laptop two</a> <span class=price>$649</span></li>
<li><a class=item href="/p/3">Laptop three</a> <span class=price>$899</span></li></ul>
<form><input type=password name=pw value="hunter2"></form></main>`

func connectProfile(t *testing.T, f *stack, profile string) (*sdk.ClientSession, error) {
	t.Helper()
	c := sdk.NewClient(&sdk.Implementation{Name: "integration", Version: "1"}, nil)
	cs, err := c.Connect(t.Context(), &sdk.StreamableClientTransport{Endpoint: f.base + "/mcp?profile=" + profile, HTTPClient: &http.Client{Transport: keyHeader{f.key}}, MaxRetries: -1}, nil)
	if err == nil {
		t.Cleanup(func() { _ = cs.Close() })
	}
	return cs, err
}

// TestMCPBrowseProfile: a client that asks for the browse profile gets the
// browsing tools and instructions, a smaller tool list, and query reads a
// page as data; the full profile is unchanged.
func TestMCPBrowseProfile(t *testing.T) {
	network := "openbase-profile-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=profile", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(gw, "0"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(profilePage)) }), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	site := "http://" + ln.Addr().String()
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	f := newStackOn(t, network)

	full := connectHTTP(t, f, f.key)
	all, err := full.cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := connectProfile(t, f, "browse")
	if err != nil {
		t.Fatal(err)
	}
	browse, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range browse.Tools {
		names[tool.Name] = true
	}
	for want := range mcp.BrowseTools {
		if !names[want] {
			t.Errorf("browse profile lacks %s (a tool by that name is not registered)", want)
		}
	}
	for _, not := range []string{"check_page", "verify_run", "record_flow", "evaluate", "run_start"} {
		if names[not] {
			t.Errorf("browse profile lists %s", not)
		}
	}
	fullJSON, _ := json.Marshal(all.Tools)
	browseJSON, _ := json.Marshal(browse.Tools)
	t.Logf("tools/list: full %d tools, %d bytes; browse %d tools, %d bytes", len(all.Tools), len(fullJSON), len(browse.Tools), len(browseJSON))
	if len(browse.Tools) > 25 || len(browseJSON)*10 > len(fullJSON)*6 {
		t.Fatalf("the browse list is not much smaller: %d of %d bytes", len(browseJSON), len(fullJSON))
	}
	if ins := cs.InitializeResult().Instructions; !strings.Contains(ins, "use query") || strings.Contains(ins, "check_page") {
		t.Fatalf("browse instructions: %s", ins)
	}
	if ins := full.cs.InitializeResult().Instructions; !strings.Contains(ins, "check_page") {
		t.Fatalf("full instructions changed: %s", ins)
	}

	a := agent{t, cs}
	a.call("navigate", map[string]any{"url": site + "/laptops"})
	out, _ := a.call("query", map[string]any{"selector": "li", "attrs": []string{}})
	var r struct {
		Count int `json:"count"`
		Items []struct {
			Selector string `json:"selector"`
			Text     string `json:"text"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(strings.SplitN(out, "\n", 2)[0]), &r); err != nil || r.Count != 3 || r.Items[1].Text != "Laptop two $649" || r.Items[1].Selector != "li >> nth=1" {
		t.Fatalf("query: %v\n%s", err, out)
	}
	out, _ = a.call("query", map[string]any{"selector": "a.item", "limit": 1})
	if !strings.Contains(out, `"href":"`+site+`/p/1"`) || !strings.Contains(out, "[1 of 3 matches") {
		t.Fatalf("query links: %s", out)
	}
	if out, _ = a.call("query", map[string]any{"selector": "input", "attrs": []string{"value"}}); strings.Contains(out, "hunter2") {
		t.Fatalf("query read a password: %s", out)
	}
	// A tool the profile leaves out still answers a call by name.
	if out, _ = a.call("sessions_list", nil); !strings.Contains(out, "RUNNING") {
		t.Fatalf("sessions_list: %s", out)
	}
	if _, err := connectProfile(t, f, "everything"); err == nil {
		t.Fatal("an unknown profile was accepted")
	}
}
