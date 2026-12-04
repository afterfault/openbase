// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import "testing"

func TestElementCandidatesLandmark(t *testing.T) {
	// A main landmark with no name is found by its role alone.
	c := ElementCandidates(Element{Role: "main", Tag: "main", ID: "content"})
	if len(c) == 0 || c[0].Selector != "role=main" {
		t.Fatalf("candidates %+v", c)
	}
	// A button keeps its role and name first.
	c = ElementCandidates(Element{Role: "button", Name: "Search", Tag: "button", Text: "Search"})
	if len(c) == 0 || c[0].Selector != `role=button[name="Search"][exact]` {
		t.Fatalf("candidates %+v", c)
	}
	// A named region is found by its name, not by its role alone.
	for _, x := range ElementCandidates(Element{Role: "region", Name: "Family", Tag: "section"}) {
		if x.Selector == "role=region" {
			t.Fatalf("bare role for a named region: %+v", x)
		}
	}
}
