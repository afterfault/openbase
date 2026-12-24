// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/browser"
)

// Tool profiles. A client picks one with ?profile= on the MCP URL (openbase
// mcp --profile). The full profile lists every tool. The browse profile lists
// the tools an agent needs to use websites, and the core profile, the default
// of openbase mcp, only the dozen it uses on almost every task, with their
// rarely used parameters left out of the listed schemas: every turn carries
// the tool list, so a small one saves context on every turn. Their
// instructions are about browsing. Tools left out of a profile, and
// parameters left out of a listed schema, still answer by name.
const (
	ProfileFull   = "full"
	ProfileBrowse = "browse"
	ProfileCore   = "core"
)

// Profiles are the accepted profile names.
var Profiles = []string{ProfileCore, ProfileBrowse, ProfileFull}

// DefaultStdioProfile is the profile openbase mcp asks for when neither
// --profile nor OPENBASE_MCP_PROFILE names one. The HTTP endpoint's default
// stays full, for clients configured with a bare URL.
const DefaultStdioProfile = ProfileCore

// CoreTools are the tools the core profile lists.
var CoreTools = map[string]bool{
	"navigate": true, "snapshot": true, "click": true, "fill": true, "type": true, "press": true,
	"select_option": true, "scroll": true, "query": true, "screenshot": true, "wait_for": true, "tabs": true,
	"handoff": true,
	// Page tools start a session by themselves, so session_create (a large
	// schema) answers by name; ending one frees a server's browser.
	"session_release": true,
}

// coreHidden are the parameters the core profile leaves out of every listed
// schema: few tasks need them, and each costs tokens on every turn. A call
// that passes one still gets it.
var coreHidden = map[string]bool{
	"sessionId": true, "timeoutMs": true, "force": true, "noRetry": true, "hrefs": true, "maxChars": true, "compact": true,
	"fullSize": true,
}

// BrowseTools are the tools the browse profile lists.
var BrowseTools = map[string]bool{
	"session_create": true, "session_release": true,
	"navigate": true, "snapshot": true, "query": true, "extract": true, "screenshot": true,
	"click": true, "type": true, "fill": true, "select_option": true, "press": true, "scroll": true,
	"hover": true, "drag": true, "wait_for": true, "tabs": true, "handle_dialog": true, "upload_file": true,
	"downloads": true, "handoff": true, "wait_for_human": true, "site_tools": true, "site_tool_call": true,
}

// savingCalls is the part of a client's instructions that keeps it from
// paying for a page twice. It names only tools every profile lists.
const savingCalls = `The result of each action already says what it changed, with refs: read it before you call snapshot or screenshot, and do not send those along with the action. To open a page and read it in one call, pass observe=snapshot to navigate. On long pages use snapshot find=<text>. To read data (links, result rows, prices, counts) use query with a CSS selector. Take a screenshot only to check how something looks: it does not help find elements.`

const browseInstructions = `OpenBase runs a real Chromium browser for you. Page tools start a session when none is open. snapshot reads a page: it lists elements with refs like [e42] that click, type, fill, select_option and press accept. ` + savingCalls + ` When a site needs a login or a CAPTCHA, call handoff, which gives a person the browser.`

// validProfile reports whether name is a profile ("" is full).
func validProfile(name string) bool { return name == "" || slices.Contains(Profiles, name) }

// profileOf is the profile the request's client chose.
func profileOf(req sdk.Request) string {
	if x := req.GetExtra(); x != nil && x.TokenInfo != nil {
		p, _ := x.TokenInfo.Extra["profile"].(string)
		return p
	}
	return ""
}

// inProfile reports whether a profile lists a tool.
func inProfile(profile, tool string) bool {
	if appToolNames[tool] || appsOnlyTools[tool] {
		// The view's own tools: listed only to clients that draw views.
		return true
	}
	switch profile {
	case ProfileBrowse:
		return BrowseTools[tool]
	case ProfileCore:
		return CoreTools[tool]
	}
	return true
}

// listed is the tool as a profile lists it: in the core profile, without
// the parameters it leaves out. t is not changed.
func listed(profile string, t *sdk.Tool) *sdk.Tool {
	if profile != ProfileCore {
		return t
	}
	in, ok := t.InputSchema.(*jsonschema.Schema)
	if !ok || in == nil || len(in.Properties) == 0 {
		return t
	}
	trimmed := *in
	trimmed.Properties = make(map[string]*jsonschema.Schema, len(in.Properties))
	trimmed.PropertyOrder = nil
	for name, p := range in.Properties {
		if !coreHidden[name] {
			trimmed.Properties[name] = p
		}
	}
	for _, name := range in.PropertyOrder {
		if !coreHidden[name] {
			trimmed.PropertyOrder = append(trimmed.PropertyOrder, name)
		}
	}
	out := *t
	out.InputSchema = &trimmed
	return &out
}

// browseInit gives a browse or core client the browsing instructions.
func browseInit(res sdk.Result, req sdk.Request) sdk.Result {
	init, ok := res.(*sdk.InitializeResult)
	if p := profileOf(req); !ok || init == nil || (p != ProfileBrowse && p != ProfileCore) {
		return res
	}
	out := *init
	out.Instructions = browseInstructions
	return &out
}

type queryIn struct {
	Selector  string   `json:"selector" jsonschema:"CSS (a.result, table tr) or a Playwright-style selector (text=Price, role=link)"`
	Attrs     []string `json:"attrs,omitempty" jsonschema:"attributes to read for each match (default [href]); href, src and action come back as absolute URLs; value reads a field's current value, never a password's"`
	Limit     int      `json:"limit,omitempty" jsonschema:"most matches to return (default 50, at most 500); count is always the total"`
	MaxText   int      `json:"maxText,omitempty" jsonschema:"characters of text per match (default 200, at most 2000)"`
	SessionID string   `json:"sessionId,omitempty"`
	Tab       string   `json:"tab,omitempty"`
}

// queryTool reads elements as data: what agents otherwise ask evaluate for.
func (s *Server) queryTool() {
	add(s, &sdk.Tool{Name: "query", Description: "Read the elements a selector matches as JSON: the total count and, for each match, its tag, visible text, the attributes you name (href by default) and a selector that targets it in click, type and the other tools. Read-only: it runs no script of yours. Use it to list links, result rows, prices or counts instead of a snapshot or evaluate.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, k *call, in queryIn) (result, error) {
			if in.Selector == "" {
				return result{}, fmt.Errorf("selector is required")
			}
			b, err := k.browser(ctx, in.SessionID)
			if err != nil {
				return result{}, err
			}
			r, err := b.Query(ctx, in.Tab, in.Selector, in.Attrs, in.Limit, in.MaxText)
			if err != nil {
				return result{}, err
			}
			out, _ := json.Marshal(r)
			text := string(out)
			if r.Count > len(r.Items) {
				text += fmt.Sprintf("\n[%d of %d matches; pass limit for more, up to %d]", len(r.Items), r.Count, browser.MaxQueryLimit)
			}
			return result{text: text}, nil
		})
}
