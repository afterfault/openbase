// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func props(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

func TestNormalizeArgs(t *testing.T) {
	scroll := props("ref", "selector", "dx", "dy", "observe", "sessionId", "tab")
	for _, c := range []struct {
		tool  string
		props map[string]bool
		in    string
		want  string
	}{
		{"scroll", scroll, `{"y":500}`, `{"dy":500}`},
		{"scroll", scroll, `{"x":-20,"y":500}`, `{"dx":-20,"dy":500}`},
		{"scroll", scroll, `{"deltaY":300}`, `{"dy":300}`},
		{"scroll", scroll, `{"direction":"down"}`, `{"dy":600}`},
		{"scroll", scroll, `{"direction":"up","amount":200}`, `{"dy":-200}`},
		{"scroll", scroll, `{"direction":"left","pixels":50}`, `{"dx":-50}`},
		{"scroll", scroll, `{"direction":"sideways"}`, `{"direction":"sideways"}`},
		{"scroll", scroll, `{"dy":1,"y":2}`, `{"dy":1,"y":2}`}, // both given: left as is
		{"scroll", scroll, `{"session_id":"s1","tab_id":"t1","dy":1}`, `{"dy":1,"sessionId":"s1","tab":"t1"}`},
		{"scroll", scroll, `{"element":"e12","dy":5}`, `{"dy":5,"ref":"e12"}`},
		{"scroll", scroll, `{"ref":"[ref=e7]"}`, `{"ref":"e7"}`},
		{"navigate", props("url", "sessionId"), `{"href":"https://a.example/"}`, `{"url":"https://a.example/"}`},
		{"navigate", props("url"), `{"URL":"https://a.example/"}`, `{"url":"https://a.example/"}`},
		{"click", props("ref", "selector", "double"), `{"element":"Submit button","ref":"e3"}`, `{"ref":"e3"}`},
		{"click", props("ref", "selector", "double"), `{"element":"#go"}`, `{"element":"#go"}`},
		{"click", props("ref", "selector", "double"), `{"doubleClick":true,"ref":"e1"}`, `{"double":true,"ref":"e1"}`},
		{"type", props("text", "ref", "selector", "submit"), `{"ref":"e1","value":"hi"}`, `{"ref":"e1","text":"hi"}`},
		{"fill", props("value", "ref", "selector", "fields"), `{"ref":"e1","text":"hi"}`, `{"ref":"e1","value":"hi"}`},
		{"press", props("key"), `{"keys":["Control","a"]}`, `{"key":"Control+a"}`},
		{"evaluate", props("expression"), `{"script":"1+1"}`, `{"expression":"1+1"}`},
		// A function's source is called, or nothing would run.
		{"evaluate", props("expression"), `{"function":" () => document.title "}`, `{"expression":"(() => document.title)()"}`},
		{"evaluate", props("expression"), `{"function":["x"]}`, `{"function":["x"]}`},
		// keys on type are key presses, not text: left for the schema to refuse.
		{"type", props("text", "ref"), `{"ref":"e1","keys":["Enter"]}`, `{"ref":"e1","keys":["Enter"]}`},
		{"type", props("text", "ref"), `{"ref":"e1","keys":["Control","a"]}`, `{"ref":"e1","keys":["Control","a"]}`},
		{"select_option", props("values", "ref"), `{"ref":"e1","value":"x"}`, `{"ref":"e1","values":["x"]}`},
		{"select_option", props("values", "ref"), `{"ref":"e1","values":"x"}`, `{"ref":"e1","values":["x"]}`},
		{"screenshot", props("fullPage", "format"), `{"full_page":true,"type":"jpeg"}`, `{"format":"jpeg","fullPage":true}`},
		{"handle_dialog", props("accept", "promptText"), `{"action":"dismiss"}`, `{"accept":false}`},
		{"handle_dialog", props("accept", "promptText"), `{"accept":true,"text":"ok"}`, `{"accept":true,"promptText":"ok"}`},
		{"drag", props("sourceRef", "sourceSelector", "targetRef", "targetSelector", "dx", "dy"), `{"from":"e1","to":"#bin"}`, `{"sourceRef":"e1","targetSelector":"#bin"}`},
		{"session_info", props("sessionId"), `{"id":"s1"}`, `{"sessionId":"s1"}`},
		{"tunnel_attach", props("tunnelId", "sessionId"), `{"id":"t1"}`, `{"tunnelId":"t1"}`},
		{"wait_for", props("text", "timeMs", "timeoutMs"), `{"timeout":3000}`, `{"timeout":3000}`}, // units unknown: left
		{"navigate", nil, `{"href":"u"}`, `{"href":"u"}`},
		{"navigate", props("url"), `[1,2]`, `[1,2]`},
		{"navigate", props("url"), ``, ``},
	} {
		got := normalizeArgs(c.props, c.tool, json.RawMessage(c.in))
		if !sameJSON(t, string(got), c.want) {
			t.Errorf("%s %s = %s, want %s", c.tool, c.in, got, c.want)
		}
	}
}

func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	if a == "" || b == "" {
		return a == b
	}
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return a == b
	}
	return reflect.DeepEqual(x, y)
}

// Every alias names an argument some tool documents: an alias to a name no
// tool has would never apply. The tools' own schemas stay as documented.
func TestAliasesNameDocumentedArguments(t *testing.T) {
	s := &Server{local: &localSide{tools: map[string]*localTool{}}}
	s.registerTools()
	all := map[string]bool{}
	for name, tool := range s.local.tools {
		p := schemaProps(tool.t.InputSchema)
		for k := range p {
			all[k] = true
		}
		if want := s.toolProps(name); !reflect.DeepEqual(p, want) {
			t.Errorf("%s: recorded arguments %v, schema has %v", name, want, p)
		}
		for alias, to := range argAliases[name] {
			if !p[to] {
				t.Errorf("%s: alias %s names %s, which it does not take", name, alias, to)
			}
			if p[alias] {
				t.Errorf("%s: alias %s is one of its own arguments", name, alias)
			}
		}
	}
	for alias, to := range argAliases["*"] {
		if !all[to] {
			t.Errorf("alias %s names %s, which no tool takes", alias, to)
		}
	}
}

// On the server, a call with an alias passes the schema check that refused
// it before ("does not declare y").
func TestServerAcceptsAliases(t *testing.T) {
	s := sdk.NewServer(&sdk.Implementation{Name: "t", Version: "test"}, nil)
	type scrollIn struct {
		DX int `json:"dx,omitempty"`
		DY int `json:"dy,omitempty"`
	}
	var got scrollIn
	sdk.AddTool(s, &sdk.Tool{Name: "scroll"}, func(_ context.Context, _ *sdk.CallToolRequest, in scrollIn) (*sdk.CallToolResult, any, error) {
		got = in
		return &sdk.CallToolResult{}, nil, nil
	})
	s.AddReceivingMiddleware(aliasing(func(string) map[string]bool { return props("dx", "dy") }))
	ctx := t.Context()
	ct, st := sdk.NewInMemoryTransports()
	if _, err := s.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "c", Version: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "scroll", Arguments: map[string]any{"y": 400}})
	if err != nil || res.IsError {
		t.Fatalf("scroll with y: %v %v", err, res)
	}
	if got.DY != 400 {
		t.Fatalf("scroll read dy %d, want 400", got.DY)
	}
}
