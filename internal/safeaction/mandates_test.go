// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package safeaction

import (
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

func TestMandatesSetting(t *testing.T) {
	id := "mdt_0123456789abcdef0123456789abcdef"
	n, err := Normalize(&contract.SafeActions{Mode: "hold", Mandates: []string{id, id}})
	if err != nil || len(n.Mandates) != 1 {
		t.Fatalf("%+v %v", n, err)
	}
	p, err := Compile(&contract.SafeActions{Mode: "hold", Mandates: []string{id}})
	if err != nil || !p.Mandates {
		t.Fatalf("%+v %v", p, err)
	}
	if p, _ := Compile(&contract.SafeActions{Mode: "hold"}); p.Mandates {
		t.Fatal("mandates on by default")
	}
	many := make([]string, MaxMandates+1)
	for i := range many {
		many[i] = "mdt_" + strings.Repeat(string(rune('a'+i%6)), 31) + string(rune('0'+i%10))
	}
	for name, c := range map[string]contract.SafeActions{
		"off":              {Mode: "off", Mandates: []string{id}},
		"block":            {Mode: "block", Mandates: []string{id}},
		"timeout approves": {Mode: "hold", OnTimeout: "approve", Mandates: []string{id}},
		"not an id":        {Mode: "hold", Mandates: []string{"mdt_XYZ"}},
		"too many":         {Mode: "hold", Mandates: many},
	} {
		if _, err := Normalize(&c); err == nil || !strings.HasPrefix(err.Error(), "browserSettings.safeActions") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
