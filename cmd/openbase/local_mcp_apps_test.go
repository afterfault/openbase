// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// startApps connects a client that draws MCP Apps views.
func (e *localEnv) startApps(extra ...string) *localMCP {
	e.t.Helper()
	cmd := exec.Command(e.bin, "mcp")
	cmd.Env = append(append([]string{}, e.env...), extra...)
	cmd.Stderr = os.Stderr
	caps := &sdk.ClientCapabilities{}
	caps.AddExtension("io.modelcontextprotocol/ui", map[string]any{"mimeTypes": []any{"text/html;profile=mcp-app"}})
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "apps-test"}, &sdk.ClientOptions{Capabilities: caps}).Connect(e.t.Context(), &sdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	m := &localMCP{t: e.t, cs: cs, cmd: cmd}
	e.t.Cleanup(func() { _ = cs.Close() })
	return m
}

// state decodes a view tool's structured result.
func appState(t *testing.T, res *sdk.CallToolResult) map[string]any {
	t.Helper()
	b, _ := json.Marshal(res.StructuredContent)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("structured result %s: %v", b, err)
	}
	return m
}

func appTools(t *testing.T, m *localMCP) map[string]*sdk.Tool {
	t.Helper()
	tools := map[string]*sdk.Tool{}
	for tool, err := range m.cs.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		tools[tool.Name] = tool
	}
	return tools
}

// In a client that draws MCP Apps views, the local session's screen is
// shown live: live_poll streams its frames, a person takes control (the
// agent's driving calls then return human_in_control, one in flight
// stops), clicks and types into the page, points at an element the agent
// then reads with annotations, and gives control back. A client that draws
// no views sees none of this.
func TestLocalMCPApps(t *testing.T) {
	e := newLocalEnv(t)
	var slow sync.WaitGroup
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/slow":
			slow.Add(1)
			defer slow.Done()
			select {
			case <-r.Context().Done():
			case <-time.After(20 * time.Second):
			}
			_, _ = fmt.Fprint(w, "<title>Slow</title>slow")
		default:
			_, _ = fmt.Fprint(w, `<title>Form</title><label>Name <input id="name"></label> <button id="greet" onclick="document.getElementById('out').textContent='Hello '+document.getElementById('name').value">Greet</button><p id="out"></p>`)
		}
	}))
	t.Cleanup(site.Close)

	plain, _ := e.start()
	for name, tool := range appTools(t, plain) {
		if strings.HasPrefix(name, "live_") || tool.Meta["ui"] != nil || tool.Meta["openbase/appsExtra"] != nil {
			t.Fatalf("a client that draws no views lists %s with %v", name, tool.Meta)
		}
	}
	if text, res := plain.call("live_poll", nil); !res.IsError || !strings.Contains(text, "does not draw views") {
		t.Fatalf("live_poll from a client without views: %v %s", res.IsError, text)
	}

	a := e.startApps()
	if ins := a.cs.InitializeResult().Instructions; !strings.Contains(ins, "live view inside the conversation") {
		t.Fatalf("the instructions do not mention the view: %s", ins)
	}
	if ins := plain.cs.InitializeResult().Instructions; strings.Contains(ins, "live view inside the conversation") {
		t.Fatal("a client that draws no views is told about the view")
	}
	tools := appTools(t, a)
	for _, name := range []string{"live_poll", "live_input", "live_control", "live_annotate", "live_sessions", "live_wall"} {
		if tools[name] == nil {
			t.Fatalf("%s is not listed", name)
		}
	}
	if ui, _ := tools["live_view"].Meta["ui"].(map[string]any); ui["resourceUri"] != "ui://openbase/live" {
		t.Fatalf("live_view has no view: %v", tools["live_view"].Meta)
	}
	if ui, _ := tools["live_poll"].Meta["ui"].(map[string]any); fmt.Sprint(ui["visibility"]) != "[app]" {
		t.Fatalf("live_poll is not app-only: %v", tools["live_poll"].Meta)
	}
	rr, err := a.cs.ReadResource(t.Context(), &sdk.ReadResourceParams{URI: "ui://openbase/live"})
	if err != nil || len(rr.Contents) != 1 || rr.Contents[0].MIMEType != "text/html;profile=mcp-app" || !strings.Contains(rr.Contents[0].Text, `content="live"`) {
		t.Fatalf("the live view resource: %v %+v", err, rr)
	}

	a.ok("navigate", map[string]any{"url": site.URL + "/"})
	_, opened := a.call("live_view", nil)
	ob, _ := opened.Meta["openbase"].(map[string]any)
	grant, _ := ob["viewGrant"].(string)
	if grant == "" {
		t.Fatalf("live_view gave the view no grant: %v", opened.Meta)
	}
	if text, res := a.call("live_control", map[string]any{"holder": "human"}); !res.IsError || !strings.Contains(text, "grant") {
		t.Fatalf("live_control without the view's grant: %s", text)
	}
	if text, res := a.call("live_control", map[string]any{"holder": "human", "grant": grant + "x"}); !res.IsError || !strings.Contains(text, "grant") {
		t.Fatalf("live_control with a wrong grant: %s", text)
	}
	var boxes map[string]struct{ X, Y, Width, Height float64 }
	out := a.ok("evaluate", map[string]any{"expression": `JSON.stringify(Object.fromEntries(["name","greet"].map(id => [id, document.getElementById(id).getBoundingClientRect()])))`})
	if i := strings.Index(out, "{"); i >= 0 {
		raw := out[i : strings.LastIndex(out, "}")+1]
		if err := json.Unmarshal([]byte(strings.ReplaceAll(raw, `\"`, `"`)), &boxes); err != nil {
			t.Fatalf("boxes %s: %v", raw, err)
		}
	}
	center := func(id string) (float64, float64) {
		b := boxes[id]
		return b.X + b.Width/2, b.Y + b.Height/2
	}

	_, res := a.call("live_poll", map[string]any{"after": 0, "waitMs": 5000})
	st := appState(t, res)
	frame, _ := st["frame"].(map[string]any)
	jpeg, _ := frame["jpeg"].(string)
	if res.IsError || jpeg == "" || st["holder"] != "agent" || st["where"] != "local" {
		t.Fatalf("first poll: %v", st)
	}
	if raw, err := jsonBytes(jpeg); err != nil || !bytes.HasPrefix(raw, []byte{0xff, 0xd8}) {
		t.Fatalf("the frame is not a JPEG: %v", err)
	}
	if w, _ := frame["deviceWidth"].(float64); w <= 0 {
		t.Fatalf("the frame has no viewport size: %v", frame)
	}
	seq := frame["seq"].(float64)
	began := time.Now()
	_, res = a.call("live_poll", map[string]any{"after": seq, "waitMs": 1500})
	if st := appState(t, res); st["frame"] != nil || time.Since(began) < time.Second {
		t.Fatalf("a still page sent a new frame or did not wait: %v after %s", st["frame"] != nil, time.Since(began))
	}

	if text, res := a.call("live_input", map[string]any{"grant": grant, "pageId": st["pageId"], "events": []any{map[string]any{"method": "Input.insertText", "params": map[string]any{"text": "x"}}}}); !res.IsError || !strings.Contains(text, "take control") {
		t.Fatalf("input without control: %s", text)
	}

	// A driving call in flight stops when the person takes control.
	done := make(chan string, 1)
	go func() {
		text, _ := a.call("navigate", map[string]any{"url": site.URL + "/slow"})
		done <- text
	}()
	time.Sleep(1500 * time.Millisecond)
	a.ok("live_control", map[string]any{"holder": "human", "grant": grant})
	select {
	case text := <-done:
		if !strings.Contains(text, "human_in_control") {
			t.Fatalf("navigate in flight: %s", text)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("navigate in flight did not stop when the person took control")
	}
	if text, res := a.call("click", map[string]any{"selector": "#greet"}); !res.IsError || !strings.Contains(text, "human_in_control") || appState(t, res)["error"] != "human_in_control" {
		t.Fatalf("click while the person holds control: %s", text)
	}
	if text := a.ok("control_state", nil); !strings.Contains(text, "control: human") {
		t.Fatalf("control_state: %s", text)
	}
	// Back on the form (the person navigates), they type a name and greet.
	pid := st["pageId"]
	nx, ny := center("name")
	gx, gy := center("greet")
	a.ok("live_input", map[string]any{"grant": grant, "pageId": pid, "events": []any{
		map[string]any{"method": "Page.navigate", "params": map[string]any{"url": site.URL + "/"}},
	}})
	time.Sleep(time.Second)
	a.ok("live_input", map[string]any{"grant": grant, "pageId": pid, "events": []any{
		map[string]any{"method": "Input.dispatchMouseEvent", "params": map[string]any{"type": "mousePressed", "x": nx, "y": ny, "button": "left", "clickCount": 1}},
		map[string]any{"method": "Input.dispatchMouseEvent", "params": map[string]any{"type": "mouseReleased", "x": nx, "y": ny, "button": "left", "clickCount": 1}},
		map[string]any{"method": "Input.insertText", "params": map[string]any{"text": "Ada"}},
		map[string]any{"method": "Input.dispatchMouseEvent", "params": map[string]any{"type": "mousePressed", "x": gx, "y": gy, "button": "left", "clickCount": 1}},
		map[string]any{"method": "Input.dispatchMouseEvent", "params": map[string]any{"type": "mouseReleased", "x": gx, "y": gy, "button": "left", "clickCount": 1}},
	}})
	if text, res := a.call("live_input", map[string]any{"grant": grant, "pageId": pid, "events": []any{map[string]any{"method": "Runtime.evaluate", "params": map[string]any{"expression": "1"}}}}); !res.IsError {
		t.Fatalf("live_input passed a call that is not input: %s", text)
	}

	// A wait for the person returns when they give control back.
	waited := make(chan string, 1)
	go func() { waited <- a.ok("wait_for_human", map[string]any{"timeoutSeconds": 30}) }()
	time.Sleep(time.Second)
	a.ok("live_control", map[string]any{"holder": "agent", "grant": grant})
	select {
	case text := <-waited:
		if !strings.Contains(text, "gave control back") {
			t.Fatalf("wait_for_human: %s", text)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("wait_for_human did not return when control came back")
	}
	if snap := a.ok("snapshot", nil); !strings.Contains(snap, "Hello Ada") {
		t.Fatalf("the person's input did not reach the page:\n%s", snap)
	}

	// Pointing: the agent's next call says so, and annotations shows it.
	_, res = a.call("live_annotate", map[string]any{"grant": grant, "pageId": pid, "x": gx, "y": gy, "note": "press this one"})
	ann := appState(t, res)
	if res.IsError || !strings.Contains(fmt.Sprint(ann["text"]), `name="Greet"`) {
		t.Fatalf("live_annotate: %v", ann)
	}
	if snap := a.ok("snapshot", nil); !strings.Contains(snap, "A person pointed at an element") {
		t.Fatalf("no note about the annotation on the next call:\n%s", snap)
	}
	if text := a.ok("annotations", nil); !strings.Contains(text, "press this one") || !strings.Contains(text, `name="Greet"`) {
		t.Fatalf("annotations: %s", text)
	}

	_, res = a.call("live_wall", nil)
	if wall := appState(t, res); res.IsError || !strings.Contains(fmt.Sprint(wall["sessions"]), "local") {
		t.Fatalf("live_wall: %v", wall)
	}
	slow.Wait()
}

func jsonBytes(b64 string) ([]byte, error) {
	var b []byte
	err := json.Unmarshal([]byte(`"`+b64+`"`), &b)
	return b, err
}
