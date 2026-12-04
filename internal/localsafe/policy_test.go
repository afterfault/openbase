// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localsafe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/safeaction"
)

func TestLoadPolicy(t *testing.T) {
	dir := t.TempDir()
	p, err := LoadPolicy(dir)
	if err != nil || p != nil {
		t.Fatalf("no file holds nothing: %+v %v", p, err)
	}
	if p := HoldPolicy(); p == nil || p.Mode != contract.SafeHold || p.OnTimeout != "reject" || p.MCPApprove || p.TimeoutMS != safeaction.DefaultTimeout.Milliseconds() {
		t.Fatalf("hold: %+v", p)
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, PolicyFile), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"mode":"hold","mcpApprove":true,"onTimeout":"approve","timeoutMs":60000}`)
	if p, err = LoadPolicy(dir); err != nil || !p.MCPApprove || p.OnTimeout != "approve" || p.TimeoutMS != 60000 {
		t.Fatalf("file: %+v %v", p, err)
	}
	write(`{"mode":"off"}`)
	if p, err = LoadPolicy(dir); err != nil || p != nil {
		t.Fatalf("off: %+v %v", p, err)
	}
	for _, bad := range []string{`{"mode":"hold","mcpAprove":true}`, `{}`, `{"mode":"maybe"}`, `{"mode":"hold"`, `{"mode":"hold","onTimeout":"later"}`} {
		write(bad)
		if _, err := LoadPolicy(dir); err == nil || !strings.Contains(err.Error(), PolicyFile) {
			t.Errorf("%s: %v, want an error naming the file", bad, err)
		}
	}
}

// A session only tightens the person's policy: mcpApprove, onTimeout
// approve, allow rules and mode off from the session loosen nothing.
func TestTighten(t *testing.T) {
	def := HoldPolicy()
	open, _ := safeaction.Normalize(&contract.SafeActions{Mode: "hold", MCPApprove: true, OnTimeout: "approve", TimeoutMS: 60000})
	block, _ := safeaction.Normalize(&contract.SafeActions{Mode: "block"})
	loose := &contract.SafeActions{Mode: "hold", MCPApprove: true, OnTimeout: "approve", TimeoutMS: 1000,
		Rules: []contract.SafeRule{{Action: "allow", Methods: []string{"POST"}}}}
	for _, c := range []struct {
		name        string
		floor, req  *contract.SafeActions
		mode, onT   string
		mcp         bool
		timeout     int64
		notes       int
		nothingHeld bool
	}{
		{"default, no session", def, nil, "hold", "reject", false, 120000, 0, false},
		{"default, session off", def, &contract.SafeActions{Mode: "off"}, "hold", "reject", false, 120000, 1, false},
		{"default, loose session", def, loose, "hold", "reject", false, 1000, 3, false},
		{"default, session asks nothing", def, &contract.SafeActions{Mode: "hold"}, "hold", "reject", false, 120000, 0, false},
		{"person allows, session asks", open, loose, "hold", "approve", true, 60000, 1, false},
		{"person allows, session does not ask", open, &contract.SafeActions{Mode: "hold"}, "hold", "reject", false, 60000, 0, false},
		{"person allows, no session", open, nil, "hold", "approve", true, 60000, 0, false},
		{"person off, session asks approve", nil, loose, "hold", "reject", false, 1000, 3, false},
		{"person off, no session", nil, nil, "", "", false, 0, 0, true},
		{"person blocks", block, &contract.SafeActions{Mode: "hold"}, "block", "reject", false, 120000, 0, false},
		{"session blocks", def, &contract.SafeActions{Mode: "block"}, "block", "reject", false, 120000, 0, false},
	} {
		eff, _, notes, err := Tighten(c.floor, c.req)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.nothingHeld {
			if eff != nil {
				t.Errorf("%s: %+v, want nothing held", c.name, eff)
			}
			continue
		}
		if eff == nil || eff.Mode != c.mode || eff.OnTimeout != c.onT || eff.MCPApprove != c.mcp || eff.TimeoutMS != c.timeout || len(notes) != c.notes || eff.Rules != nil {
			t.Errorf("%s: %+v notes %q", c.name, eff, notes)
		}
	}
	if _, _, _, err := Tighten(def, &contract.SafeActions{Mode: "hold", OnTimeout: "later"}); err == nil {
		t.Fatal("bad session settings accepted")
	}
}
