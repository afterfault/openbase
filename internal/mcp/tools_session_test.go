// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"reflect"
	"testing"
)

// session_create passes the stealth fields to POST /v1/sessions.
func TestCreateStealthSettings(t *testing.T) {
	on := true
	bs := map[string]any{}
	createIn{Stealth: &on, Mode: "personal", HumanInput: true}.stealthSettings(bs)
	want := map[string]any{"stealth": true, "mode": "personal", "humanInput": true}
	if !reflect.DeepEqual(bs, want) {
		t.Fatalf("browserSettings %v, want %v", bs, want)
	}
	bs = map[string]any{}
	createIn{}.stealthSettings(bs)
	if len(bs) != 0 {
		t.Fatalf("unset fields added %v", bs)
	}
}
