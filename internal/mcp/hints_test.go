// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestHint(t *testing.T) {
	snap := &sdk.Tool{Name: "snapshot", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}}
	hint(snap)
	if !snap.Annotations.IdempotentHint {
		t.Error("a read-only tool should be idempotent")
	}
	if snap.Meta["anthropic/alwaysLoad"] != true || snap.Meta["anthropic/maxResultSizeChars"] != 100_000 {
		t.Errorf("snapshot meta = %v", snap.Meta)
	}
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"anthropic/alwaysLoad":true`, `"anthropic/maxResultSizeChars":100000`, `"idempotentHint":true`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("tools/list JSON lacks %s: %s", want, b)
		}
	}

	rel := &sdk.Tool{Name: "session_release", Annotations: &sdk.ToolAnnotations{DestructiveHint: ptr(true)}}
	hint(rel)
	if rel.Annotations.IdempotentHint {
		t.Error("a destructive tool must not be marked idempotent")
	}
	if rel.Meta["anthropic/alwaysLoad"] != true {
		t.Error("session_release is core loop")
	}

	other := &sdk.Tool{Name: "perf_trace", Meta: sdk.Meta{"keep": 1}}
	hint(other)
	if len(other.Meta) != 1 {
		t.Errorf("a tool outside the tables keeps its meta unchanged: %v", other.Meta)
	}
}
