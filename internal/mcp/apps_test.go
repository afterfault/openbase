// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"errors"
	"strings"
	"testing"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/store"
)

func uiCaps(types ...any) *sdk.ClientCapabilities {
	c := &sdk.ClientCapabilities{}
	c.AddExtension(uiExtension, map[string]any{"mimeTypes": types})
	return c
}

// A client draws views when it names the extension with an HTML type (or
// no type list); a client naming only other types, or none, does not.
func TestAppsCaps(t *testing.T) {
	for _, c := range []struct {
		name string
		caps *sdk.ClientCapabilities
		want bool
	}{
		{"html", uiCaps(uiMIME), true},
		{"empty list", uiCaps(), true},
		{"other type only", uiCaps("application/x-other"), false},
		{"no extension", &sdk.ClientCapabilities{}, false},
		{"no capabilities", nil, false},
	} {
		if got := appsCaps(c.caps); got != c.want {
			t.Errorf("%s: appsCaps = %v, want %v", c.name, got, c.want)
		}
	}
}

// Over HTTP the connection's stored flag decides, whatever the request's
// session says.
func TestAppsReqReadsTheStoredFlag(t *testing.T) {
	req := func(apps bool) *sdk.CallToolRequest {
		return &sdk.CallToolRequest{Extra: &sdk.RequestExtra{TokenInfo: &sdkauth.TokenInfo{Extra: map[string]any{"mcp": &store.MCPSession{ID: "m", Apps: apps}}}}}
	}
	if !appsReq(req(true)) || appsReq(req(false)) || appsReq(&sdk.CallToolRequest{}) {
		t.Fatal("appsReq does not follow the connection's stored flag")
	}
}

// A client that draws no views gets neither the app tools, nor live_wall,
// nor tools listed only for views, nor the ui metadata; one that draws
// views gets everything, without the internal mark.
func TestForClient(t *testing.T) {
	tools := []*sdk.Tool{
		{Name: "navigate"},
		{Name: "session_create", Meta: uiMeta(liveAppURI)},
		{Name: "live_poll", Meta: appOnlyMeta(liveAppURI)},
		{Name: "live_wall", Meta: uiMeta(wallAppURI)},
		{Name: "live_view", Meta: sdk.Meta{"ui": map[string]any{"resourceUri": liveAppURI}, appsExtraKey: true}},
	}
	plain := forClient(false, tools)
	if len(plain) != 2 || plain[0].Name != "navigate" || plain[1].Name != "session_create" || plain[1].Meta != nil {
		t.Fatalf("a client without views gets %v", names(plain))
	}
	if tools[1].Meta["ui"] == nil {
		t.Fatal("forClient changed the registered tool")
	}
	apps := forClient(true, tools)
	if len(apps) != len(tools) {
		t.Fatalf("a client with views gets %v", names(apps))
	}
	for _, tool := range apps {
		if _, ok := tool.Meta[appsExtraKey]; ok {
			t.Fatalf("%s carries the internal mark", tool.Name)
		}
	}
	if apps[4].Meta["ui"] == nil {
		t.Fatal("live_view lost its view")
	}
}

func names(tools []*sdk.Tool) []string {
	var out []string
	for _, t := range tools {
		out = append(out, t.Name)
	}
	return out
}

// granting gives the results that open a view a grant, for clients that
// draw views only, and keeps a grant a relayed result already has.
func TestGranting(t *testing.T) {
	call := func(name string, apps bool, res *sdk.CallToolResult) *sdk.CallToolResult {
		t.Helper()
		next := func(context.Context, string, sdk.Request) (sdk.Result, error) { return res, nil }
		req := &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{Name: name},
			Extra: &sdk.RequestExtra{TokenInfo: &sdkauth.TokenInfo{Extra: map[string]any{"mcp": &store.MCPSession{ID: "m", Apps: apps}}}}}
		out, err := granting(func(*sdk.CallToolRequest) string { return "g1" })(next)(t.Context(), "tools/call", req)
		if err != nil {
			t.Fatal(err)
		}
		return out.(*sdk.CallToolResult)
	}
	if g := viewGrantOf(call("live_view", true, &sdk.CallToolResult{}).Meta); g != "g1" {
		t.Fatalf("live_view for a views client: grant %q", g)
	}
	kept := &sdk.CallToolResult{Meta: sdk.Meta{"openbase": map[string]any{"sessionId": "s", "viewGrant": "server"}}}
	if out := call("session_create", true, kept); viewGrantOf(out.Meta) != "server" {
		t.Fatalf("a relayed grant was replaced: %v", out.Meta)
	}
	if out := call("live_view", false, &sdk.CallToolResult{}); out.Meta != nil {
		t.Fatalf("a client without views got a grant: %v", out.Meta)
	}
	if out := call("navigate", true, &sdk.CallToolResult{}); out.Meta != nil {
		t.Fatalf("a tool that opens no view got a grant: %v", out.Meta)
	}
	if out := call("live_view", true, &sdk.CallToolResult{IsError: true}); out.Meta != nil {
		t.Fatalf("an error got a grant: %v", out.Meta)
	}
}

// The view's sentence is in the instructions once for a client that draws
// views and never for one that does not, also when relayed.
func TestWithAppsInstructions(t *testing.T) {
	relayed := "Use the browser. " + appsInstructions
	if got := withAppsInstructions(relayed, false); got != "Use the browser." {
		t.Fatalf("for a client without views: %q", got)
	}
	if got := withAppsInstructions(relayed, true); strings.Count(got, appsInstructions) != 1 {
		t.Fatalf("for a client with views: %q", got)
	}
}

// A legacy initialize gets the view's sentence when its parameters name the
// extension, before the session has stored them.
func TestAppsListingInitialize(t *testing.T) {
	next := func(context.Context, string, sdk.Request) (sdk.Result, error) {
		return &sdk.InitializeResult{Instructions: "Use the browser."}, nil
	}
	for _, apps := range []bool{true, false} {
		p := &sdk.InitializeParams{Capabilities: &sdk.ClientCapabilities{}}
		if apps {
			p.Capabilities = appsClientCaps()
		}
		res, err := appsListing(next)(t.Context(), "initialize", &sdk.ServerRequest[*sdk.InitializeParams]{Params: p})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(res.(*sdk.InitializeResult).Instructions, appsInstructions); got != apps {
			t.Fatalf("client drawing views=%v: instructions mention the view=%v", apps, got)
		}
	}
}

// Local mode's steering tools refuse a call without this connection's
// grant before anything else.
func TestLocalSteeringNeedsTheGrant(t *testing.T) {
	l := &localSide{grant: "right"}
	for _, g := range []string{"", "wrong", "righ", "right "} {
		if _, _, err := l.liveControl(t.Context(), nil, liveControlIn{Holder: store.HolderHuman, Grant: g}); !errors.Is(err, errNoGrant) {
			t.Fatalf("live_control with grant %q: %v", g, err)
		}
		if _, _, err := l.liveInput(t.Context(), nil, liveInputIn{Grant: g}); !errors.Is(err, errNoGrant) {
			t.Fatalf("live_input with grant %q: %v", g, err)
		}
		if _, _, err := l.liveAnnotate(t.Context(), nil, liveAnnotateIn{Grant: g}); !errors.Is(err, errNoGrant) {
			t.Fatalf("live_annotate with grant %q: %v", g, err)
		}
	}
}
