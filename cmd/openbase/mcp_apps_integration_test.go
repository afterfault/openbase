// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// connectApps connects an MCP client that draws MCP Apps views.
func connectApps(t *testing.T, f *stack, key string) agent {
	t.Helper()
	caps := &sdk.ClientCapabilities{}
	caps.AddExtension("io.modelcontextprotocol/ui", map[string]any{"mimeTypes": []any{"text/html;profile=mcp-app"}})
	c := sdk.NewClient(&sdk.Implementation{Name: "apps-integration", Version: "1"}, &sdk.ClientOptions{Capabilities: caps})
	cs, err := c.Connect(t.Context(), &sdk.StreamableClientTransport{Endpoint: f.base + "/mcp", HTTPClient: &http.Client{Transport: keyHeader{key}}, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return agent{t, cs}
}

func appsTools(t *testing.T, a agent) map[string]*sdk.Tool {
	t.Helper()
	tools := map[string]*sdk.Tool{}
	for tool, err := range a.cs.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		tools[tool.Name] = tool
	}
	return tools
}

func appsState(t *testing.T, res *sdk.CallToolResult) map[string]any {
	t.Helper()
	b, _ := json.Marshal(res.StructuredContent)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("structured result %s: %v", b, err)
	}
	return m
}

// appsForm is a page with fixed positions, so the view's clicks land.
const appsForm = `<title>Form</title><body style="margin:0;font:20px sans-serif">` +
	`<input id="name" style="position:absolute;left:20px;top:20px;width:300px;height:40px;font:20px sans-serif">` +
	`<button id="greet" style="position:absolute;left:340px;top:20px;width:100px;height:40px" onclick="document.getElementById('out').textContent='Hello '+document.getElementById('name').value">Greet</button>` +
	`<p id="out" style="position:absolute;left:20px;top:80px"></p></body>`

// In a client that draws MCP Apps views, a server session's screen is
// shown live: live_poll returns its frames without keeping it alive, a
// person takes control (the agent's driving calls then return
// human_in_control), clicks and types into the page, gives control back,
// and points at an element the agent then reads with annotations. A
// client that draws no views sees none of this.
func TestMCPApps(t *testing.T) {
	f := newStack(t)

	plain := connectHTTP(t, f, f.key)
	for name, tool := range appsTools(t, plain) {
		if strings.HasPrefix(name, "live_") && name != "live_view" || tool.Meta["ui"] != nil {
			t.Fatalf("a client that draws no views lists %s with %v", name, tool.Meta)
		}
	}
	if msg := plain.fail("live_poll", nil); !strings.Contains(msg, "does not draw views") {
		t.Fatalf("live_poll from a client without views: %s", msg)
	}

	a := connectApps(t, f, f.key)
	if ins := a.cs.InitializeResult().Instructions; !strings.Contains(ins, "live view inside the conversation") {
		t.Fatalf("the instructions do not mention the view: %s", ins)
	}
	tools := appsTools(t, a)
	for _, name := range []string{"live_poll", "live_input", "live_control", "live_annotate", "live_sessions", "live_wall"} {
		if tools[name] == nil {
			t.Fatalf("%s is not listed", name)
		}
	}
	if ui, _ := tools["session_create"].Meta["ui"].(map[string]any); ui["resourceUri"] != "ui://openbase/live" {
		t.Fatalf("session_create has no view: %v", tools["session_create"].Meta)
	}
	if ui, _ := tools["live_input"].Meta["ui"].(map[string]any); fmt.Sprint(ui["visibility"]) != "[app]" {
		t.Fatalf("live_input is not app-only: %v", tools["live_input"].Meta)
	}
	rr, err := a.cs.ReadResource(t.Context(), &sdk.ReadResourceParams{URI: "ui://openbase/wall"})
	if err != nil || len(rr.Contents) != 1 || rr.Contents[0].MIMEType != "text/html;profile=mcp-app" || !strings.Contains(rr.Contents[0].Text, `content="wall"`) {
		t.Fatalf("the wall view resource: %v %+v", err, rr)
	}

	if st := appsState(t, a.result("live_poll", map[string]any{"waitMs": -1})); st["status"] != "idle" {
		t.Fatalf("live_poll before any session: %v", st)
	}

	opened := a.result("session_create", nil)
	created, _ := text(opened)
	ob, _ := opened.Meta["openbase"].(map[string]any)
	grant, _ := ob["viewGrant"].(string)
	if grant == "" {
		t.Fatalf("session_create gave the view no grant: %v", opened.Meta)
	}
	if plainRes := plain.result("session_create", nil); plainRes.Meta["openbase"] != nil {
		if pob, _ := plainRes.Meta["openbase"].(map[string]any); pob["viewGrant"] != nil {
			t.Fatal("a client that draws no views got a view grant")
		}
	}
	m := sessionPattern.FindStringSubmatch(created)
	if m == nil {
		t.Fatalf("session_create: %s", created)
	}
	id := m[1]
	a.call("navigate", map[string]any{"url": "data:text/html," + url.PathEscape(appsForm)})

	before, err := f.db.Lookup(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	st := appsState(t, a.result("live_poll", map[string]any{"waitMs": 5000}))
	frame, _ := st["frame"].(map[string]any)
	jpeg, _ := frame["jpeg"].(string)
	if jpeg == "" || st["holder"] != "agent" || st["where"] != "server" || st["sessionId"] != id || st["pageId"] == "" {
		t.Fatalf("first poll: %v", st)
	}
	var raw []byte
	if err := json.Unmarshal([]byte(`"`+jpeg+`"`), &raw); err != nil || !bytes.HasPrefix(raw, []byte{0xff, 0xd8}) {
		t.Fatalf("the frame is not a JPEG: %v", err)
	}
	if w, _ := frame["deviceWidth"].(float64); w <= 0 {
		t.Fatalf("the frame has no viewport size: %v", frame)
	}
	page := st["pageId"]
	seq := frame["seq"].(float64)
	time.Sleep(1100 * time.Millisecond)
	began := time.Now()
	if st := appsState(t, a.result("live_poll", map[string]any{"after": seq, "waitMs": 1500})); st["frame"] != nil || time.Since(began) < time.Second {
		t.Fatalf("a still page sent a new frame or did not wait: %v", st["frame"] != nil)
	}
	after, err := f.db.Lookup(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if after.ExpiresAt.After(before.ExpiresAt) {
		t.Fatalf("watching extended the session: expiry %s, then %s", before.ExpiresAt, after.ExpiresAt)
	}

	click := func(x, y float64) []any {
		return []any{
			map[string]any{"method": "Input.dispatchMouseEvent", "params": map[string]any{"type": "mousePressed", "x": x, "y": y, "button": "left", "clickCount": 1}},
			map[string]any{"method": "Input.dispatchMouseEvent", "params": map[string]any{"type": "mouseReleased", "x": x, "y": y, "button": "left", "clickCount": 1}},
		}
	}
	for _, g := range []string{"", grant + "0", "1." + strings.Repeat("0", 64)} {
		if msg := a.fail("live_control", map[string]any{"holder": "human", "grant": g}); !strings.Contains(msg, "grant") {
			t.Fatalf("live_control with grant %q: %s", g, msg)
		}
	}
	other := connectApps(t, f, f.key)
	if msg := other.fail("live_control", map[string]any{"sessionId": id, "holder": "human", "grant": grant}); !strings.Contains(msg, "grant") {
		t.Fatalf("another MCP connection steered with this one's grant: %s", msg)
	}
	if msg := a.fail("live_input", map[string]any{"grant": grant, "pageId": page, "events": click(170, 40)}); !strings.Contains(msg, "take control") {
		t.Fatalf("input without control: %s", msg)
	}
	a.call("live_control", map[string]any{"holder": "human", "grant": grant})
	if msg := a.fail("click", map[string]any{"selector": "#greet"}); !strings.Contains(msg, "human_in_control") {
		t.Fatalf("the agent's click while a person holds control: %s", msg)
	}
	events := append(click(170, 40), map[string]any{"method": "Input.insertText", "params": map[string]any{"text": "Ada"}})
	events = append(events, click(390, 40)...)
	a.call("live_input", map[string]any{"grant": grant, "pageId": page, "events": events})
	if msg := a.fail("live_input", map[string]any{"grant": grant, "pageId": page, "events": []any{map[string]any{"method": "Runtime.evaluate", "params": map[string]any{"expression": "1"}}}}); !strings.Contains(msg, "not live-view input") {
		t.Fatalf("live_input passed a call that is not input: %s", msg)
	}
	if st := appsState(t, a.result("live_poll", map[string]any{"waitMs": -1})); st["holder"] != "human" || !strings.Contains(fmt.Sprint(st["by"]), "apps-integration") {
		t.Fatalf("state while the person holds control: %v", st)
	}
	a.call("live_control", map[string]any{"holder": "agent", "grant": grant})
	if snap, _ := a.call("snapshot", nil); !strings.Contains(snap, "Hello Ada") {
		t.Fatalf("the person's input did not reach the page:\n%s", snap)
	}

	ann := appsState(t, a.result("live_annotate", map[string]any{"grant": grant, "pageId": page, "x": 390, "y": 40, "note": "press this one"}))
	if !strings.Contains(fmt.Sprint(ann["text"]), `name="Greet"`) {
		t.Fatalf("live_annotate: %v", ann)
	}
	if list, _ := a.call("annotations", nil); !strings.Contains(list, "press this one") || !strings.Contains(list, `by "live view"`) {
		t.Fatalf("annotations: %s", list)
	}

	if wall, _ := a.call("live_wall", nil); !strings.Contains(wall, id) {
		t.Fatalf("live_wall: %s", wall)
	}
	if lv, _ := a.call("live_view", nil); !strings.Contains(lv, "shown live in this conversation") {
		t.Fatalf("live_view: %s", lv)
	}
}
