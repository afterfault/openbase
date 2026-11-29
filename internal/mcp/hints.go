// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import sdk "github.com/modelcontextprotocol/go-sdk/mcp"

// coreLoop names the tools nearly every task uses. Clients that defer tool
// definitions behind a search (Claude Code's tool search) load these up
// front, so an agent's first page costs no search round trip.
var coreLoop = map[string]bool{
	"session_create": true, "session_release": true, "navigate": true,
	"snapshot": true, "click": true, "type": true, "fill": true, "press": true,
}

// largeResults are tools whose answer is the page itself. Claude Code saves a
// result over 50,000 characters to a file the agent must then read; these may
// return up to the limit below inline instead.
var largeResults = map[string]int{"snapshot": 100_000, "extract": 100_000}

// hint adds the annotations and _meta keys MCP clients use to schedule calls:
// read-only tools are also idempotent (safe to retry once on a new
// connection), core-loop tools ask to be loaded up front, and page-sized
// results ask for a higher inline limit.
func hint(t *sdk.Tool) {
	if t.Annotations != nil && t.Annotations.ReadOnlyHint {
		t.Annotations.IdempotentHint = true
	}
	if !coreLoop[t.Name] && largeResults[t.Name] == 0 {
		return
	}
	m := sdk.Meta{}
	for k, v := range t.Meta {
		m[k] = v
	}
	if coreLoop[t.Name] {
		m["anthropic/alwaysLoad"] = true
	}
	if n := largeResults[t.Name]; n > 0 {
		m["anthropic/maxResultSizeChars"] = n
	}
	t.Meta = m
}
