// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/contract"
)

func TestHeldAndOutcomeLines(t *testing.T) {
	now := time.Now()
	exp := now.Add(60 * time.Second)
	a := contract.Action{ID: "act_1", Method: "POST", URL: "https://shop.test/checkout", ResourceType: "Document", OnTimeout: "reject", ExpiresAt: &exp}
	got := heldLine(a, now)
	want := "request held: act_1 (POST https://shop.test/checkout), awaiting a decision; approve or reject it with decide_action, or list_pending_actions\nwith no decision it is rejected automatically in 1m0s"
	if got != want {
		t.Errorf("held line\n%q\nwant\n%q", got, want)
	}
	a.OnTimeout = "approve"
	if got := heldLine(a, now); !strings.HasSuffix(got, "approved and sent automatically in 1m0s") {
		t.Errorf("approve-on-timeout line %q", got)
	}
	for _, c := range []struct {
		status string
		by     string
		want   string
	}{
		{contract.ActionRejected, "timeout", "timed out with no decision and was rejected: nothing was sent"},
		{contract.ActionApproved, "timeout", "timed out with no decision and was approved automatically: it was sent"},
		{contract.ActionApproved, "api", "was approved by api: it was sent"},
		{contract.ActionRejected, "api", "was rejected by api: nothing was sent"},
		{contract.ActionGone, "browser", "was dropped: the page closed before a decision, so nothing was sent"},
	} {
		x := a
		x.Status, x.DecidedBy = c.status, c.by
		if got := outcomeLine(x); got != "held request act_1 (POST https://shop.test/checkout) "+c.want {
			t.Errorf("%s by %s: %q", c.status, c.by, got)
		}
	}
	if got := (errPageHeld{a}).Error(); !strings.Contains(got, "act_1") || !strings.Contains(got, "decide_action") {
		t.Errorf("refusal %q", got)
	}
	if withHoldNotes("", "page") != "page" || withHoldNotes("note", "") != "note" || withHoldNotes("note", "page") != "note\npage" {
		t.Error("withHoldNotes")
	}
}

func TestTrackUntrack(t *testing.T) {
	c := &conn{}
	c.track("s1", contract.Action{ID: "a"}, contract.Action{ID: "b"}, contract.Action{ID: "a"})
	if len(c.held["s1"]) != 2 {
		t.Fatalf("tracked %+v", c.held)
	}
	c.untrack("s1", "a")
	if len(c.held["s1"]) != 1 || c.held["s1"][0].ID != "b" {
		t.Fatalf("after untrack %+v", c.held)
	}
	c.untrack("s1", "b")
	if _, ok := c.held["s1"]; ok {
		t.Fatal("an emptied session stays tracked")
	}
	for i := range 150 {
		c.track("s2", contract.Action{ID: fmt.Sprint(i)})
	}
	if l := c.held["s2"]; len(l) != 100 || l[0].ID != "50" {
		t.Fatalf("cap kept %d, first %s", len(l), l[0].ID)
	}
}

// listTools registers the tools on a bare server and lists them as a
// client sees them.
func listTools(t *testing.T) []*sdk.Tool {
	t.Helper()
	s := &Server{conns: map[*sdk.ServerSession]*conn{}}
	s.srv = sdk.NewServer(&sdk.Implementation{Name: "openbase", Version: "test"}, &sdk.ServerOptions{Instructions: instructions})
	s.sessionTools()
	s.actionTools()
	s.pageTools()
	s.devTools()
	s.runTools()
	s.observeTools()
	s.verifyTools()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	ct, st := sdk.NewInMemoryTransports()
	ss, err := s.srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "client", Version: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	var tools []*sdk.Tool
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		tools = append(tools, tool)
	}
	return tools
}

// What agents read says "recording", never "replay".
func TestToolCopySaysRecording(t *testing.T) {
	names := map[string]*sdk.Tool{}
	for _, tool := range listTools(t) {
		names[tool.Name] = tool
		schema, _ := json.Marshal(tool.InputSchema)
		if text := strings.ToLower(tool.Description + string(schema)); strings.Contains(text, "replay") {
			t.Errorf("tool %s says replay: %s %s", tool.Name, tool.Description, schema)
		}
	}
	if strings.Contains(strings.ToLower(instructions), "replay") {
		t.Error("the server instructions say replay")
	}
	for _, name := range []string{"recording", "drag", "decide_action"} {
		if names[name] == nil {
			t.Errorf("no %s tool", name)
		}
	}
	if names["replay"] != nil {
		t.Error("a tool is still named replay")
	}
}
