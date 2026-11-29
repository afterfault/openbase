// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"encoding/json"
	"fmt"
)

// withDefaultExit returns session_create arguments with options.egress.exit
// set to exit, unless the call already chose an exit or proxies of its own.
// Arguments it cannot read as objects are passed on unchanged, so the server
// reports the mistake instead of the bridge hiding it.
func withDefaultExit(raw json.RawMessage, exit string) (any, error) {
	in := map[string]any{}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("session_create arguments: %w", err)
		}
	}
	if choseProxies(in["proxies"]) {
		return in, nil
	}
	var opts map[string]any
	switch o := in["options"].(type) {
	case nil:
		opts = map[string]any{}
	case map[string]any:
		opts = o
	default:
		return in, nil
	}
	if choseProxies(opts["proxies"]) {
		return in, nil
	}
	var eg map[string]any
	switch e := opts["egress"].(type) {
	case nil:
		eg = map[string]any{}
	case map[string]any:
		eg = e
	default:
		return in, nil
	}
	if _, ok := eg["exit"]; ok {
		return in, nil
	}
	eg["exit"] = exit
	opts["egress"] = eg
	in["options"] = opts
	return in, nil
}

// choseProxies reports whether a proxies value asks for proxies: true, a
// non-empty list or any other non-empty value. Absent, false, null and an
// empty list do not.
func choseProxies(v any) bool {
	switch p := v.(type) {
	case nil:
		return false
	case bool:
		return p
	case []any:
		return len(p) > 0
	case string:
		return p != ""
	default:
		return true
	}
}
