// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Agents often guess an argument's name from other browser tools: x and y
// for scroll's dx and dy, href for navigate's url, script for evaluate's
// expression, session_id for sessionId. Each tool documents one name per
// argument; a call that uses a common other name is read as if it used the
// documented one instead of being refused. The schemas stay as documented,
// and an argument is renamed only when the tool has the documented one and
// the call did not also pass it.

// argAliases maps, per tool, a name agents use to the documented one. The
// "*" entry applies to every tool.
var argAliases = map[string]map[string]string{
	"*":        {"session": "sessionId", "tabId": "tab", "element": "ref", "elementRef": "ref", "css": "selector", "cssSelector": "selector"},
	"navigate": {"href": "url", "link": "url", "uri": "url", "address": "url", "website": "url", "page": "url"},
	"scroll":   {"x": "dx", "y": "dy", "deltaX": "dx", "deltaY": "dy", "scrollX": "dx", "scrollY": "dy"},
	"drag": {"x": "dx", "y": "dy", "deltaX": "dx", "deltaY": "dy",
		"from": "sourceRef", "source": "sourceRef", "startRef": "sourceRef", "fromRef": "sourceRef", "sourceElement": "sourceRef",
		"to": "targetRef", "target": "targetRef", "endRef": "targetRef", "toRef": "targetRef", "targetElement": "targetRef"},
	// type's keys is not text: keys: ["Enter"] is a key press, which press
	// does; the call is refused rather than typing the word.
	"type":            {"value": "text", "input": "text", "content": "text"},
	"fill":            {"text": "value", "input": "value", "content": "value"},
	"press":           {"keys": "key", "keyName": "key", "combo": "key", "shortcut": "key"},
	"select_option":   {"value": "values", "option": "values", "options": "values", "label": "values"},
	"evaluate":        {"script": "expression", "code": "expression", "js": "expression", "javascript": "expression", "function": "expression", "expr": "expression"},
	"click":           {"doubleClick": "double", "dblclick": "double"},
	"screenshot":      {"type": "format", "full": "fullPage"},
	"wait_for":        {"ms": "timeMs"},
	"handle_dialog":   {"text": "promptText", "prompt": "promptText", "value": "promptText"},
	"session_use":     {"id": "sessionId"},
	"session_info":    {"id": "sessionId"},
	"session_release": {"id": "sessionId"},
	"session_extend":  {"id": "sessionId"},
	"tunnel_attach":   {"id": "tunnelId", "tunnel": "tunnelId"},
	"inbox_messages":  {"address": "inbox", "email": "inbox"},
	"approve_action":  {"id": "actionId"},
	"reject_action":   {"id": "actionId"},
	"decide_action":   {"id": "actionId"},
	"run_start":       {"name": "task", "title": "task"},
}

// listArgs are arguments that take a list: a single value is one item.
var listArgs = map[string]bool{"values": true, "viewports": true, "levels": true}

// refShape is a ref as snapshot prints it: e42, ref=e42 or [ref=e42].
var refShape = regexp.MustCompile(`^\[?(?:ref=)?(e\d+)\]?$`)

// fold is a name without case, underscores or hyphens: full_page and
// FullPage both fold to fullpage.
func fold(s string) string {
	return strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(s))
}

// normalizeArgs returns a call's arguments with the names agents guess
// renamed to the ones the tool documents (props, its schema's properties),
// and single values made lists where the tool takes a list. Arguments that
// are not a JSON object, and calls with nothing to rename, come back as they
// were.
func normalizeArgs(props map[string]bool, tool string, raw json.RawMessage) json.RawMessage {
	if len(props) == 0 || len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var in map[string]any
	if dec.Decode(&in) != nil || in == nil {
		return raw
	}
	if !normalizeMap(props, tool, in) {
		return raw
	}
	out, err := json.Marshal(in)
	if err != nil {
		return raw
	}
	return out
}

// alias is the documented name for k in tool's or every tool's aliases,
// matched without case, underscores or hyphens (tab_id is tabId), or "".
func alias(tool, k string) string {
	f := fold(k)
	for _, set := range []map[string]string{argAliases[tool], argAliases["*"]} {
		for from, to := range set {
			if fold(from) == f {
				return to
			}
		}
	}
	return ""
}

// normalizeMap renames in place and reports whether anything changed.
func normalizeMap(props map[string]bool, tool string, in map[string]any) bool {
	changed := false
	rename := func(from, to string) {
		if _, has := in[to]; has || !props[to] {
			if from == "element" && to == "ref" && (in["ref"] != nil || in["selector"] != nil) {
				// A description of the element, as some tools take next to
				// the ref: dropped when the call names the element anyway.
				delete(in, from)
				changed = true
			}
			return
		}
		v := in[from]
		switch to {
		case "ref", "sourceRef", "targetRef":
			s, ok := v.(string)
			if !ok {
				return
			}
			if m := refShape.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
				v = m[1]
				break
			}
			if from == "element" {
				// A description of the element, as some tools take next to
				// the ref: dropped when the call names the element anyway.
				if in["ref"] != nil || in["selector"] != nil {
					delete(in, from)
					changed = true
				}
				return
			}
			// Not a ref: a selector, when the tool takes one.
			sel := strings.TrimSuffix(to, "Ref") + "Selector"
			if to == "ref" {
				sel = "selector"
			}
			if _, has := in[sel]; has || !props[sel] {
				return
			}
			to = sel
		case "text", "value", "key", "expression":
			if to == "expression" && fold(from) == "function" {
				// A function's source, as other browser tools take it: call
				// it, or the result is the function and nothing runs.
				s, ok := v.(string)
				if !ok {
					return
				}
				v = "(" + strings.TrimSpace(s) + ")()"
				break
			}
			if list, ok := v.([]any); ok && len(list) > 0 {
				// keys: ["Control", "a"] is the chord Control+a.
				parts := make([]string, 0, len(list))
				for _, p := range list {
					s, ok := p.(string)
					if !ok {
						return
					}
					parts = append(parts, s)
				}
				sep := ""
				if to == "key" {
					sep = "+"
				}
				v = strings.Join(parts, sep)
			}
		case "double":
			if _, ok := v.(bool); !ok {
				return
			}
		}
		delete(in, from)
		in[to] = v
		changed = true
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	for _, k := range keys {
		if props[k] {
			continue
		}
		if to := alias(tool, k); to != "" {
			rename(k, to)
			continue
		}
		// session_id, full_page, SessionID: the documented name in
		// another case or with underscores.
		for p := range props {
			if fold(p) == fold(k) {
				rename(k, p)
				break
			}
		}
	}
	if tool == "scroll" {
		changed = scrollDirection(props, in) || changed
	}
	if tool == "handle_dialog" {
		changed = dialogAction(props, in) || changed
	}
	for k := range listArgs {
		if v, ok := in[k]; ok && props[k] {
			if _, isList := v.([]any); !isList && v != nil {
				in[k] = []any{v}
				changed = true
			}
		}
	}
	if r, ok := in["ref"].(string); ok && props["ref"] {
		if m := refShape.FindStringSubmatch(strings.TrimSpace(r)); m != nil && m[1] != r {
			in["ref"] = m[1]
			changed = true
		}
	}
	return changed
}

// scrollPage is how far a scroll with a direction and no amount goes.
const scrollPage = 600

// scrollDirection reads {direction: "down", amount: 300} as dy 300.
func scrollDirection(props map[string]bool, in map[string]any) bool {
	d, ok := in["direction"].(string)
	if !ok || props["direction"] || !props["dx"] || !props["dy"] || in["dx"] != nil || in["dy"] != nil {
		return false
	}
	amount := float64(scrollPage)
	var amountKey string
	for _, k := range []string{"amount", "pixels", "distance", "by"} {
		if v, has := in[k]; has && !props[k] {
			n, ok := number(v)
			if !ok {
				return false
			}
			amount, amountKey = n, k
			break
		}
	}
	key, sign := "", 1.0
	switch strings.ToLower(d) {
	case "down":
		key = "dy"
	case "up":
		key, sign = "dy", -1
	case "right":
		key = "dx"
	case "left":
		key, sign = "dx", -1
	default:
		return false
	}
	delete(in, "direction")
	if amountKey != "" {
		delete(in, amountKey)
	}
	in[key] = sign * amount
	return true
}

// dialogAction reads {action: "accept"} or {action: "dismiss"} as accept.
func dialogAction(props map[string]bool, in map[string]any) bool {
	a, ok := in["action"].(string)
	if !ok || props["action"] || !props["accept"] || in["accept"] != nil {
		return false
	}
	switch strings.ToLower(a) {
	case "accept", "ok", "confirm", "yes":
		in["accept"] = true
	case "dismiss", "cancel", "reject", "no":
		in["accept"] = false
	default:
		return false
	}
	delete(in, "action")
	return true
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	}
	return 0, false
}

// schemaProps are the property names of a tool's input schema, whatever
// form it has (a *jsonschema.Schema here, a map from a server's tool list).
func schemaProps(schema any) map[string]bool {
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil
	}
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	out := make(map[string]bool, len(s.Properties))
	for k := range s.Properties {
		out[k] = true
	}
	return out
}

// aliasing is a receiving middleware that renames the arguments of each
// tools/call before the tool reads them; props gives a tool's documented
// argument names.
func aliasing(props func(tool string) map[string]bool) sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			if method == "tools/call" {
				if cr, ok := req.(*sdk.CallToolRequest); ok && cr.Params != nil {
					cr.Params.Arguments = normalizeArgs(props(cr.Params.Name), cr.Params.Name, cr.Params.Arguments)
				}
			}
			return next(ctx, method, req)
		}
	}
}
