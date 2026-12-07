// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestHideSecrets(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"calls": []any{map[string]any{"body": `{"p":"hunter2<x>"}`, "url": "https://a.test/x?q=hunter2<x>"}}})
	out, ok := hideSecrets(raw, []string{"hunter2<x>", "ab"})
	if !ok || bytes.Contains(out, []byte("hunter2")) {
		t.Fatalf("%s %v", out, ok)
	}
	// A secret that is JSON syntax would break the capture: it is dropped.
	if _, ok := hideSecrets([]byte(`{"a":true}`), []string{"true"}); ok {
		t.Fatal("a broken capture was kept")
	}
}
