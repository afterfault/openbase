// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"encoding/json"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// TestCoreProfile: local mode in the core profile lists the dozen core
// tools, without the parameters it leaves out, and leaves the full tools
// as they were; every core tool is a registered tool.
func TestCoreProfile(t *testing.T) {
	core, err := newLocal(LocalOptions{ToolProfile: ProfileCore, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for name := range CoreTools {
		if core.tools[name] == nil {
			t.Errorf("core tool %s is not registered", name)
		}
		if !core.listed[name] {
			t.Errorf("core profile does not list %s", name)
		}
	}
	for name := range core.listed {
		if !CoreTools[name] {
			t.Errorf("core profile lists %s", name)
		}
	}
	click := listed(ProfileCore, core.tools["click"].t)
	props := click.InputSchema.(*jsonschema.Schema).Properties
	if props["ref"] == nil || props["observe"] == nil {
		t.Fatalf("core click lost a kept parameter: %v", props)
	}
	for hidden := range coreHidden {
		if props[hidden] != nil {
			t.Errorf("core click lists %s", hidden)
		}
	}
	// The registered tool keeps every parameter: a call may still pass one.
	if core.tools["click"].t.InputSchema.(*jsonschema.Schema).Properties["timeoutMs"] == nil {
		t.Fatal("listing changed the registered schema")
	}
	if b, _ := json.Marshal(click.InputSchema); len(b) == 0 {
		t.Fatal("trimmed schema does not marshal")
	}
	full, err := newLocal(LocalOptions{ToolProfile: ProfileFull, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if len(full.listed) <= 2*len(core.listed) || !full.listed[localStatusName] {
		t.Fatalf("full lists %d tools, core %d", len(full.listed), len(core.listed))
	}
}
