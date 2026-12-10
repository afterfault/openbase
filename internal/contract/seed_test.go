// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestSeedValidatesPageState(t *testing.T) {
	ok := Seed{Carry: CarryItems, Tabs: []SeedTab{{URL: "https://a.test/", IndexedDB: json.RawMessage(`[{"name":"x"}]`), Forms: json.RawMessage(`[]`), Scroll: &[2]float64{0, 400}}}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", MaxCarryIndexedDBBytes)
	for name, s := range map[string]Seed{
		"unknown carry":      {Carry: []string{"heap"}},
		"carry repeated":     {Carry: []string{"forms", "forms", "forms", "forms"}},
		"too many skips":     {Skipped: make([]CarrySkip, MaxCarrySkips+1)},
		"idb not a list":     {Tabs: []SeedTab{{URL: "https://a.test/", IndexedDB: json.RawMessage(`{"__proto__":1}`)}}},
		"forms not a list":   {Tabs: []SeedTab{{URL: "https://a.test/", Forms: json.RawMessage(`"x"`)}}},
		"invalid JSON":       {Tabs: []SeedTab{{URL: "https://a.test/", Forms: json.RawMessage(`[1,`)}}},
		"NaN scroll":         {Tabs: []SeedTab{{URL: "https://a.test/", Scroll: &[2]float64{math.NaN(), 0}}}},
		"huge scroll":        {Tabs: []SeedTab{{URL: "https://a.test/", Scroll: &[2]float64{0, 1e12}}}},
		"idb over the cap":   {Tabs: []SeedTab{{URL: "https://a.test/", IndexedDB: json.RawMessage(`["` + big + `"]`)}}},
		"forms over the cap": {Tabs: []SeedTab{{URL: "https://a.test/", Forms: json.RawMessage(`["` + strings.Repeat("y", MaxCarryFormBytes) + `"]`)}}},
	} {
		if s.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
