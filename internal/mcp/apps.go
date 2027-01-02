// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	_ "embed"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/store"
)

// MCP Apps (the io.modelcontextprotocol/ui extension): a client that
// supports it draws a tool's result with an HTML view the server provides,
// inside the conversation. OpenBase uses it to show a session's screen live
// where the person already is: live_view and session_create show one
// session, live_wall every running session of the project. The person
// watches, takes control and gives it back, points at elements and writes
// to the agent from the view.
//
// The view needs no network of its own: it reaches OpenBase only through
// the app-only tools below (live_poll, live_input, live_control,
// live_annotate, live_sessions), which the client relays over this same MCP
// connection. So it works the same for a local browser, a server session
// and a server on localhost, and no live-view token is ever handed to the
// page. Clients that do not support the extension see the tools as before:
// without the view's metadata, the app-only tools and live_wall.

const (
	// uiExtension is the MCP Apps extension's identifier.
	uiExtension = "io.modelcontextprotocol/ui"
	// uiMIME is the view's content type.
	uiMIME = "text/html;profile=mcp-app"
	// liveAppURI is the view of one session; wallAppURI the wall of all.
	liveAppURI = "ui://openbase/live"
	wallAppURI = "ui://openbase/wall"
)

//go:embed apps/view.html
var appHTML string

// appsOff turns the views off for every client (OPENBASE_MCP_APPS=off),
// for a client whose support for the extension misbehaves.
var appsOff = strings.EqualFold(os.Getenv("OPENBASE_MCP_APPS"), "off")

// appsClient reports whether the client on ss draws MCP Apps views.
func appsClient(ss *sdk.ServerSession) bool {
	if appsOff || ss == nil {
		return false
	}
	ip := ss.InitializeParams()
	if ip == nil {
		return false
	}
	return appsCaps(ip.Capabilities)
}

// appsReq reports whether the client a request came from draws views. The
// HTTP server runs stateless, so there it is the connection's stored flag
// (set at initialize); over stdio, the session's initialize parameters.
func appsReq(req sdk.Request) bool {
	if appsOff || req == nil {
		return false
	}
	if ex := req.GetExtra(); ex != nil && ex.TokenInfo != nil {
		if m, ok := ex.TokenInfo.Extra["mcp"].(*store.MCPSession); ok && m != nil {
			return m.Apps
		}
	}
	ss, _ := req.GetSession().(*sdk.ServerSession)
	return appsClient(ss)
}

// appsCaps reports whether a client's capabilities name the extension with
// an HTML view type.
func appsCaps(caps *sdk.ClientCapabilities) bool {
	if appsOff || caps == nil {
		return false
	}
	v, ok := caps.Extensions[uiExtension]
	if !ok {
		return false
	}
	settings, _ := v.(map[string]any)
	types, _ := settings["mimeTypes"].([]any)
	if len(types) == 0 {
		return true // mimeTypes is required, but an empty list still names the extension
	}
	for _, t := range types {
		if s, _ := t.(string); strings.HasPrefix(s, "text/html") {
			return true
		}
	}
	return false
}

// appsClientCaps are the capabilities OpenBase's own MCP clients (the
// bridge and local mode's link to the server) announce, so the server
// lists the app tools; what reaches the person's client is filtered again
// by that client's own capabilities.
func appsClientCaps() *sdk.ClientCapabilities {
	c := &sdk.ClientCapabilities{}
	c.AddExtension(uiExtension, map[string]any{"mimeTypes": []any{uiMIME}})
	return c
}

// uiMeta is a tool's _meta that draws its result with the view at uri.
func uiMeta(uri string) sdk.Meta {
	return sdk.Meta{"ui": map[string]any{"resourceUri": uri}}
}

// appOnlyMeta marks a tool only the view may call: clients hide it from the
// model and refuse the model's calls to it.
func appOnlyMeta(uri string) sdk.Meta {
	return sdk.Meta{"ui": map[string]any{"resourceUri": uri, "visibility": []any{"app"}}}
}

// appsOnlyTools are model tools that exist only for clients that draw
// views: without one, sessions_list covers them.
var appsOnlyTools = map[string]bool{"live_wall": true}

// appsProfileTools are listed to a client that draws views in every tool
// profile: the agent calls live_view to put the screen in front of the
// person, even in the core profile, which leaves it out for other clients.
var appsProfileTools = map[string]bool{"live_view": true}

// appsExtraKey marks a tool listed only because the client draws views
// (appsProfileTools outside the profile); forClient drops it for other
// clients and never passes the mark on.
const appsExtraKey = "openbase/appsExtra"

// appTool reports whether t is only for the view.
func appTool(t *sdk.Tool) bool {
	ui, _ := t.Meta["ui"].(map[string]any)
	if ui == nil {
		return false
	}
	vis, ok := ui["visibility"]
	if !ok {
		return false
	}
	var list []string
	switch v := vis.(type) {
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				list = append(list, s)
			}
		}
	case []string:
		list = v
	}
	return !slices.Contains(list, "model")
}

// forClient is the tools/list a client gets: unchanged for a client that
// draws views; else without the app tools, the apps-only tools and the
// views' metadata.
func forClient(apps bool, tools []*sdk.Tool) []*sdk.Tool {
	out := make([]*sdk.Tool, 0, len(tools))
	for _, t := range tools {
		_, extra := t.Meta[appsExtraKey]
		if !apps && (appTool(t) || appsOnlyTools[t.Name] || extra) {
			continue
		}
		_, ui := t.Meta["ui"]
		if extra || (ui && !apps) {
			tt := *t
			tt.Meta = maps.Clone(t.Meta)
			delete(tt.Meta, appsExtraKey)
			if !apps {
				delete(tt.Meta, "ui")
			}
			if len(tt.Meta) == 0 {
				tt.Meta = nil
			}
			t = &tt
		}
		out = append(out, t)
	}
	return out
}

// appsListing filters tools/list and resources/list by what the client
// draws, and refuses the app tools to a client that draws no views. The
// views are left out of resources/list for every client (MCP Apps finds
// them through the tools' metadata), so clients that offer resources to
// the person do not offer them.
func appsListing(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		apps := appsReq(req)
		if method == "tools/call" {
			if cr, ok := req.(*sdk.CallToolRequest); ok && cr.Params != nil && appToolNames[cr.Params.Name] && !apps {
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: cr.Params.Name + " serves the live view of MCP Apps clients; this client does not draw views. Use live_view for a link."}}}, nil
			}
		}
		res, err := next(ctx, method, req)
		if err != nil {
			return res, err
		}
		switch r := res.(type) {
		case *sdk.ListToolsResult:
			if r == nil {
				return res, nil
			}
			out := *r
			out.Tools = forClient(apps, r.Tools)
			return &out, nil
		case *sdk.ListResourcesResult:
			if r == nil {
				return res, nil
			}
			out := *r
			out.Resources = slices.DeleteFunc(slices.Clone(r.Resources), func(x *sdk.Resource) bool { return strings.HasPrefix(x.URI, "ui://") })
			return &out, nil
		case *sdk.InitializeResult:
			// During initialize the session has not stored the client's
			// parameters yet: read them from the request.
			if p, ok := req.GetParams().(*sdk.InitializeParams); ok && p != nil {
				apps = apps || appsCaps(p.Capabilities)
			}
			if r != nil {
				out := *r
				out.Instructions = withAppsInstructions(out.Instructions, apps)
				return &out, nil
			}
		case *sdk.DiscoverResult:
			// The sessionless protocol's discover: the client's
			// capabilities come with the request, and the session has them
			// once the handler ran.
			if r != nil {
				out := *r
				out.Instructions = withAppsInstructions(out.Instructions, apps || appsReq(req))
				return &out, nil
			}
		}
		return res, nil
	}
}

// withAppsInstructions adds the view's sentence to instructions for a
// client that draws views, once, and takes it out for one that does not
// (the stdio bridge relays the server's, which has it: the bridge draws).
func withAppsInstructions(s string, apps bool) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, appsInstructions, ""))
	if apps {
		s = strings.TrimSpace(s + " " + appsInstructions)
	}
	return s
}

// appsInstructions tell an agent on a client that draws views what the
// person sees.
const appsInstructions = "This client shows OpenBase's live view inside the conversation: call live_view once when you start browser work (session_create shows it too) so the person sees the session's screen live; they can take control (your driving tools then return human_in_control until they give it back; wait_for_human waits for that), point at elements (annotations lists them) and write to you. live_wall shows every running session at once."

// addApps registers the views on srv. Every server that answers MCP
// clients (the server's, the bridge's and local mode's) serves them from
// this binary.
func addApps(srv *sdk.Server) {
	for uri, kind := range map[string]string{liveAppURI: "live", wallAppURI: "wall"} {
		html := strings.Replace(appHTML, "__OPENBASE_VIEW__", kind, 1)
		name, desc := "OpenBase live view", "The session's screen, live: watch, take control, point at elements and write to the agent."
		if kind == "wall" {
			name, desc = "OpenBase agent wall", "Every running session's screen, live, with the same controls for the one in focus."
		}
		srv.AddResource(&sdk.Resource{URI: uri, Name: name, Description: desc, MIMEType: uiMIME},
			func(_ context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
				return &sdk.ReadResourceResult{Contents: []*sdk.ResourceContents{{
					URI: req.Params.URI, MIMEType: uiMIME, Text: html,
					// No connect, resource or frame domains: the view
					// talks to OpenBase only through the client.
					Meta: sdk.Meta{"ui": map[string]any{"prefersBorder": false}},
				}}}, nil
			})
	}
}

// The app tools' arguments and results. The server (apps_server.go) and
// local mode (apps_local.go) each serve them for their sessions.

type livePollIn struct {
	SessionID string `json:"sessionId,omitempty" jsonschema:"the session to show; default: this connection's current session"`
	PageID    string `json:"pageId,omitempty" jsonschema:"the tab to show; default: the session's active tab"`
	After     int64  `json:"after,omitempty" jsonschema:"seq of the last frame the view has: the call waits for a newer one"`
	WaitMs    int    `json:"waitMs,omitempty" jsonschema:"how long to wait for a newer frame, at most 10000 (default 5000)"`
	Width     int    `json:"width,omitempty" jsonschema:"widest frame the view can show in pixels; above 1280 a local session sends sharper frames, up to 2560 wide, when the page is not moving (default 1280)"`
}

// liveFrame is one JPEG of the tab. DeviceWidth and DeviceHeight are the
// page's viewport in CSS pixels, which input coordinates use.
type liveFrame struct {
	Seq          int64   `json:"seq"`
	JPEG         []byte  `json:"jpeg"`
	DeviceWidth  float64 `json:"deviceWidth,omitempty"`
	DeviceHeight float64 `json:"deviceHeight,omitempty"`
}

type liveTab struct {
	ID     string `json:"id"`
	URL    string `json:"url"`
	Title  string `json:"title"`
	Active bool   `json:"active,omitempty"`
	// Owner is "human", "agent:<name>", or "" for a tab no one owns.
	Owner string `json:"owner,omitempty"`
}

// liveStep is one of the agent's recent tool calls on the session.
type liveStep struct {
	Tool string `json:"tool"`
	At   int64  `json:"at"` // Unix milliseconds
	// OK is nil while the call runs.
	OK      *bool  `json:"ok,omitempty"`
	Summary string `json:"summary,omitempty"`
}

// liveState is what the view draws: the session, who holds control, its
// tabs and the newest frame.
type liveState struct {
	SessionID string `json:"sessionId"`
	// Where is "local" (this machine's browser) or "server".
	Where string `json:"where"`
	// Status is "running", "idle" (no browser yet: it opens with the
	// agent's next page call) or "ended".
	Status string `json:"status"`
	// Holder is "agent" or "human"; By names the person holding control.
	Holder string     `json:"holder"`
	By     string     `json:"by,omitempty"`
	PageID string     `json:"pageId,omitempty"`
	Tabs   []liveTab  `json:"tabs"`
	Frame  *liveFrame `json:"frame,omitempty"` // nil: no newer frame within waitMs
	Steps  []liveStep `json:"steps,omitempty"` // the agent's latest calls, oldest first, at most 5
	// Held counts actions waiting for a person's decision; DecideURL is
	// where a person decides them (approving is not done from this view).
	Held      int    `json:"heldActions,omitempty"`
	DecideURL string `json:"decideUrl,omitempty"`
	// Note says why a frame or control is not available, for the person.
	Note string `json:"note,omitempty"`
}

type liveInputIn struct {
	SessionID string           `json:"sessionId,omitempty" jsonschema:"the session; default: this connection's current session"`
	PageID    string           `json:"pageId" jsonschema:"the tab the input is for"`
	Events    []liveInputEvent `json:"events" jsonschema:"CDP calls to make in order: Input.dispatchMouseEvent, Input.dispatchKeyEvent, Input.insertText, Page.navigate, Page.reload, Page.getNavigationHistory or Page.navigateToHistoryEntry"`
	Grant     string           `json:"grant,omitempty" jsonschema:"the view's grant, from the _meta of the result that opened the view"`
}

type liveInputEvent struct {
	Method string         `json:"method"`
	Params map[string]any `json:"params,omitempty"`
}

// liveInputMethods are the calls live_input passes on: what a person does
// on a page, as in the server's live view.
var liveInputMethods = map[string]bool{
	"Input.dispatchMouseEvent": true, "Input.dispatchKeyEvent": true, "Input.insertText": true,
	"Page.navigate": true, "Page.reload": true, "Page.getNavigationHistory": true, "Page.navigateToHistoryEntry": true,
}

type liveControlIn struct {
	SessionID string `json:"sessionId,omitempty" jsonschema:"the session; default: this connection's current session"`
	Holder    string `json:"holder" jsonschema:"human to take control of the browser, agent to give it back"`
	Grant     string `json:"grant,omitempty" jsonschema:"the view's grant, from the _meta of the result that opened the view"`
}

type liveAnnotateIn struct {
	SessionID string  `json:"sessionId,omitempty" jsonschema:"the session; default: this connection's current session"`
	PageID    string  `json:"pageId" jsonschema:"the tab pointed at"`
	X         float64 `json:"x" jsonschema:"left of the point or box, in the page's CSS pixels"`
	Y         float64 `json:"y" jsonschema:"top of the point or box, in the page's CSS pixels"`
	Width     float64 `json:"width,omitempty" jsonschema:"box width; 0 for a point"`
	Height    float64 `json:"height,omitempty" jsonschema:"box height; 0 for a point"`
	Note      string  `json:"note,omitempty" jsonschema:"what the person says about it"`
	Grant     string  `json:"grant,omitempty" jsonschema:"the view's grant, from the _meta of the result that opened the view"`
}

// liveAnnotation is what the agent's annotations tool will report about
// it: Text describes the element, as the agent reads it.
type liveAnnotation struct {
	ID   int64  `json:"id"`
	Text string `json:"text"`
}

type liveSessionsIn struct {
	All bool `json:"all,omitempty" jsonschema:"every running session of the project, not only this connection's"`
}

type liveSession struct {
	ID     string `json:"id"`
	Where  string `json:"where"` // "local" or "server"
	Status string `json:"status"`
	URL    string `json:"url,omitempty"`
	Title  string `json:"title,omitempty"`
	Holder string `json:"holder,omitempty"`
	// StartedBy names the client that started it, when not this one.
	StartedBy string `json:"startedBy,omitempty"`
	Current   bool   `json:"current,omitempty"` // this connection's current session
}

type liveSessions struct {
	Sessions []liveSession `json:"sessions"`
	// All: the list is every running session of the project.
	All bool `json:"all,omitempty"`
}

// liveApp serves the app tools for one kind of MCP server. Each method
// returns its structured result and a short line of text for the
// result's content.
type liveApp interface {
	livePoll(ctx context.Context, req *sdk.CallToolRequest, in livePollIn) (liveState, string, error)
	liveInput(ctx context.Context, req *sdk.CallToolRequest, in liveInputIn) (liveState, string, error)
	liveControl(ctx context.Context, req *sdk.CallToolRequest, in liveControlIn) (liveState, string, error)
	liveAnnotate(ctx context.Context, req *sdk.CallToolRequest, in liveAnnotateIn) (liveAnnotation, string, error)
	liveSessions(ctx context.Context, req *sdk.CallToolRequest, in liveSessionsIn) (liveSessions, string, error)
	// liveWall serves the model's live_wall: the same list, as text for
	// the agent, and the wall view for the person.
	liveWall(ctx context.Context, req *sdk.CallToolRequest, in liveSessionsIn) (liveSessions, string, error)
}

// liveForwarder is a liveApp that passes some calls on unchanged: local
// mode, for a session on the server. liveForward returns nil to serve the
// call here.
type liveForwarder interface {
	liveForward(ctx context.Context, req *sdk.CallToolRequest) *sdk.CallToolResult
}

// appToolNames are the tools only the view calls.
var appToolNames = map[string]bool{"live_poll": true, "live_input": true, "live_control": true, "live_annotate": true, "live_sessions": true}

// addAppTools registers the app tools and live_wall on srv, served by a.
// They skip the call pipeline of the agent's tools on purpose: a person
// watching is not one of the session's steps, is not recorded in an eval
// run and does not keep the session alive.
func addAppTools(srv *sdk.Server, a liveApp) []string {
	fw, _ := a.(liveForwarder)
	appTool := func(name, desc string, readOnly bool) *sdk.Tool {
		return &sdk.Tool{Name: name, Description: desc, Meta: appOnlyMeta(liveAppURI), Annotations: &sdk.ToolAnnotations{ReadOnlyHint: readOnly}}
	}
	addTyped(srv, fw, appTool("live_poll", "The live view's frames: the session's state and its newest frame, waiting up to waitMs for one newer than after.", true), a.livePoll)
	addTyped(srv, fw, appTool("live_input", "The live view's input: a person's mouse, keyboard and navigation on a tab, while they hold control.", false), a.liveInput)
	addTyped(srv, fw, appTool("live_control", "The live view's control button: a person takes control of the browser or gives it back.", false), a.liveControl)
	addTyped(srv, fw, appTool("live_annotate", "The live view's pointer: a person points at an element (a point or a box, with a note) for the agent.", false), a.liveAnnotate)
	addTyped(srv, fw, appTool("live_sessions", "The agent wall's list of running sessions.", true), a.liveSessions)
	addTyped(srv, fw, &sdk.Tool{Name: "live_wall",
		Description: "Show the person a live wall of the running browser sessions (this connection's, or every one of the project with all): each screen live, and the one they pick in focus to take control, point at elements or write to you. Returns the sessions as text.",
		Meta:        uiMeta(wallAppURI), Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}}, a.liveWall)
	return []string{"live_poll", "live_input", "live_control", "live_annotate", "live_sessions", "live_wall"}
}

// addTyped adds a tool whose handler returns a structured result and a
// line of text.
func addTyped[In, Out any](srv *sdk.Server, fw liveForwarder, t *sdk.Tool, h func(context.Context, *sdk.CallToolRequest, In) (Out, string, error)) {
	sdk.AddTool(srv, t, func(ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, any, error) {
		if fw != nil {
			if res := fw.liveForward(ctx, req); res != nil {
				return res, nil, nil
			}
		}
		out, text, err := h(ctx, req, in)
		if err != nil {
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: describe(err)}}}, nil, nil
		}
		if text == "" {
			text = "ok"
		}
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}, StructuredContent: out}, nil, nil
	})
}

// grantTools are the tools whose results give an app client's view its
// grant (_meta.openbase.viewGrant): those that open a view, and the view's
// session list.
var grantTools = map[string]bool{"session_create": true, "session_use": true, "live_view": true, "live_wall": true, "live_sessions": true}

// errNoGrant refuses a call that steers a session without the view's grant.
var errNoGrant = errors.New("this view cannot steer the session: its grant is missing or expired; open the live view again (live_view)")

// granting puts a view grant from mint in the results of grantTools for a
// client that draws views, unless the result has one (a server's result
// relayed by local mode keeps the server's). Steering calls (take or give
// back control, input, pointing) need it: a host shows result metadata to
// the view, not to the model, so a host that let the model call app-only
// tools still could not act as the person.
func granting(mint func(req *sdk.CallToolRequest) string) sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			res, err := next(ctx, method, req)
			cr, ok := req.(*sdk.CallToolRequest)
			out, isCall := res.(*sdk.CallToolResult)
			if err != nil || !ok || !isCall || out == nil || out.IsError || cr.Params == nil || !grantTools[cr.Params.Name] {
				return res, err
			}
			if !appsReq(cr) || viewGrantOf(out.Meta) != "" {
				return res, err
			}
			g := mint(cr)
			if g == "" {
				return res, err
			}
			if out.Meta == nil {
				out.Meta = sdk.Meta{}
			}
			ob, _ := out.Meta["openbase"].(map[string]any)
			ob = maps.Clone(ob)
			if ob == nil {
				ob = map[string]any{}
			}
			ob["viewGrant"] = g
			out.Meta["openbase"] = ob
			return out, nil
		}
	}
}

// viewGrantOf reads a result's view grant.
func viewGrantOf(m sdk.Meta) string {
	ob, _ := m["openbase"].(map[string]any)
	g, _ := ob["viewGrant"].(string)
	return g
}
