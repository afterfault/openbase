// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"unicode/utf8"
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

// hostileText is page text that JSON encoders like to grow: HTML
// characters, CJK, line and paragraph separators, and control characters.
func hostileText(n int) string {
	var b strings.Builder
	for b.Len() < n {
		b.WriteString("<i>&amp;</i>漢字テキスト\u2028\u2029\x01\x1f\"\\")
	}
	return b.String()
}

// What the source agent budgets is what every hop measures: page state is
// kept in the encoder's canonical form and the seed is encoded the same
// way by the agent and by the control plane, so page state at its cap stays
// at its cap on the wire and in Validate.
func TestSeedEncodingKeepsPageStateSizes(t *testing.T) {
	str, err := json.Marshal(hostileText(64 << 10))
	if err != nil {
		t.Fatal(err)
	}
	// As JSON.stringify writes it: no HTML or line-separator escapes.
	item, err := CanonicalJSON(unescapeHTML(str))
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := CanonicalJSON(item); string(again) != string(item) || strings.Contains(string(item), `\u003c`) {
		t.Fatal("canonical form is not stable, or escapes HTML")
	}
	var idb strings.Builder
	idb.WriteString("[")
	for idb.Len()+len(item)+2 <= MaxCarryIndexedDBBytes {
		if idb.Len() > 1 {
			idb.WriteString(",")
		}
		idb.Write(item)
	}
	idb.WriteString("]")
	forms := `[{"v":` + string(item) + `}]`
	seed := Seed{Carry: CarryItems, Cookies: json.RawMessage(`[{"name":"a","value":"<&>"}]`),
		Tabs: []SeedTab{{URL: "https://a.test/", IndexedDB: json.RawMessage(idb.String()), Forms: json.RawMessage(forms)}}}
	if err := seed.Validate(); err != nil || len(seed.Tabs[0].IndexedDB) < MaxCarryIndexedDBBytes-len(item)-2 {
		t.Fatalf("seed at its cap (%d bytes): %v", len(seed.Tabs[0].IndexedDB), err)
	}
	// Source agent -> control plane -> fork agent.
	hop := seed
	for i := range 2 {
		b, err := MarshalSeed(hop)
		if err != nil {
			t.Fatal(err)
		}
		var next Seed
		if err := json.Unmarshal(b, &next); err != nil {
			t.Fatal(err)
		}
		if err := next.Validate(); err != nil {
			t.Fatalf("hop %d: %v", i, err)
		}
		if len(next.Tabs[0].IndexedDB) != len(seed.Tabs[0].IndexedDB) || len(next.Tabs[0].Forms) != len(seed.Tabs[0].Forms) {
			t.Fatalf("hop %d: idb %d -> %d bytes, forms %d -> %d", i, len(seed.Tabs[0].IndexedDB), len(next.Tabs[0].IndexedDB), len(seed.Tabs[0].Forms), len(next.Tabs[0].Forms))
		}
		hop = next
	}
}

// unescapeHTML undoes encoding/json's HTML and line-separator escapes, as
// JSON.stringify writes the text.
func unescapeHTML(b []byte) []byte {
	s := strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&", `\u2028`, "\u2028", `\u2029`, "\u2029").Replace(string(b))
	return []byte(s)
}

// Page state over the caps is left out per tab and per item, and reported;
// the rest of the seed stays and the seed is valid.
func TestFitPageStateLeavesOutWhatIsOverTheCaps(t *testing.T) {
	half := json.RawMessage(`["` + strings.Repeat("x", MaxCarryIndexedDBBytes/2) + `"]`)
	seed := Seed{Carry: CarryItems, Cookies: json.RawMessage(`[]`), Skipped: make([]CarrySkip, 0), Tabs: []SeedTab{
		{URL: "https://a.test/", Local: [][2]string{{"k", "v"}}, IndexedDB: half, Forms: json.RawMessage(`["` + strings.Repeat("f", MaxCarryFormBytes-4) + `"]`)},
		{URL: "https://b.test/", Session: [][2]string{{"k", "v"}}, IndexedDB: half, Forms: json.RawMessage(`["ok"]`)},
		{URL: "https://c.test/", IndexedDB: json.RawMessage(`[1]`), Forms: json.RawMessage(`["` + strings.Repeat("g", 100) + `"]`)},
	}}
	if seed.Validate() == nil {
		t.Fatal("over the caps and valid")
	}
	seed.FitPageState()
	if err := seed.Validate(); err != nil {
		t.Fatal(err)
	}
	if seed.Tabs[0].IndexedDB == nil || seed.Tabs[1].IndexedDB != nil || seed.Tabs[2].IndexedDB == nil ||
		seed.Tabs[0].Forms == nil || seed.Tabs[1].Forms != nil || seed.Tabs[2].Forms != nil || len(seed.Tabs[0].Local) != 1 || len(seed.Tabs[1].Session) != 1 {
		t.Fatalf("fitted %+v", seed.Tabs)
	}
	want := []CarrySkip{{Item: "indexeddb", Tab: 1, Reason: "limit", Count: 1}, {Item: "forms", Tab: 1, Reason: "limit", Count: 1}, {Item: "forms", Tab: 2, Reason: "limit", Count: 1}}
	if len(seed.Skipped) != len(want) {
		t.Fatalf("skipped %+v", seed.Skipped)
	}
	for i := range want {
		if seed.Skipped[i] != want[i] {
			t.Fatalf("skipped %+v", seed.Skipped)
		}
	}
	// A full skip list still reports what was left out.
	seed = Seed{Skipped: make([]CarrySkip, MaxCarrySkips), Tabs: []SeedTab{{URL: "https://a.test/", IndexedDB: json.RawMessage(`["` + strings.Repeat("x", MaxCarryIndexedDBBytes) + `"]`)}}}
	for i := range seed.Skipped {
		seed.Skipped[i] = CarrySkip{Item: "forms", Reason: "missing", Count: 1}
	}
	seed.FitPageState()
	if seed.Validate() != nil || len(seed.Skipped) != MaxCarrySkips || seed.Skipped[MaxCarrySkips-1].Item != "indexeddb" {
		t.Fatalf("full list: %+v", seed.Skipped[MaxCarrySkips-1])
	}
}

// A report from a sandbox, which runs untrusted pages, is bounded before the
// control plane keeps or returns it.
func TestCarriedCleanBoundsAHostileReport(t *testing.T) {
	seed := Seed{Carry: []string{"indexeddb"}, Cookies: json.RawMessage(`[{"name":"a"},{"name":"b"}]`),
		Tabs: []SeedTab{{URL: "https://a.test/", Local: [][2]string{{"a", "b"}}}}}
	c := Carried{Cookies: -5, Tabs: 99, LocalStorage: 1 << 30, SessionStorage: -1,
		IndexedDB: &CarriedIDB{Databases: 1 << 30, Records: -3}, Forms: &CarriedFields{Fields: 7}, Scroll: &CarriedScroll{Tabs: 4}}
	for i := range 2000 {
		c.Skipped = append(c.Skipped, CarrySkip{Item: "x\u001b[31m", Tab: -i, Reason: "limit", Count: -9})
		c.Skipped = append(c.Skipped, CarrySkip{Item: "indexeddb", Tab: 1 << 20, What: "\x1b[31m" + strings.Repeat("漢", 300) + "\xff", Reason: "limit", Count: -9})
		c.Skipped = append(c.Skipped, CarrySkip{Item: "forms", Reason: "pwned\n"})
	}
	c.Clean(seed)
	if c.Cookies != 0 || c.Tabs != 1 || c.LocalStorage != 1 || c.SessionStorage != 0 || c.IndexedDB.Databases != MaxCarryDatabases || c.IndexedDB.Records != 0 ||
		c.Forms != nil || c.Scroll != nil || len(c.Skipped) != MaxCarrySkips {
		t.Fatalf("cleaned %+v (%d skips)", c, len(c.Skipped))
	}
	for _, k := range c.Skipped {
		if k.Item != "indexeddb" || k.Tab != MaxSeedTabs-1 || k.Count != 1 || len(k.What) > MaxCarryWhat || !utf8.ValidString(k.What) || strings.ContainsAny(k.What, "\x1b\n") {
			t.Fatalf("skip %+v", k)
		}
	}
	src := Seed{Skipped: c.Skipped}
	src.Skipped = append(src.Skipped, CarrySkip{Item: "page", Reason: "timeout", Count: 1})
	src.FitPageState()
	if len(src.Skipped) != MaxCarrySkips {
		t.Fatalf("source skips %d", len(src.Skipped))
	}
}
