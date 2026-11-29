// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"encoding/json"
	"fmt"
)

// withDefaultExit returns session_create arguments with egress.exit set to
// exit, unless the call already chose an exit or proxies of its own.
func withDefaultExit(raw json.RawMessage, exit string) (any, error) {
	in := map[string]any{}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("session_create arguments: %w", err)
		}
	}
	opts, _ := in["options"].(map[string]any)
	if opts == nil {
		opts = map[string]any{}
	}
	if _, ok := opts["proxies"]; ok {
		return in, nil
	}
	eg, _ := opts["egress"].(map[string]any)
	if eg == nil {
		eg = map[string]any{}
	}
	if _, ok := eg["exit"]; ok {
		return in, nil
	}
	eg["exit"] = exit
	opts["egress"] = eg
	in["options"] = opts
	return in, nil
}
