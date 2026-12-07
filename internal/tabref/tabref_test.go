// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package tabref_test

import (
	"testing"

	"github.com/afterfault/openbase/internal/tabref"
)

// TestRefOnlyFromProof: a Ref names a tab only when the browser listed the
// id as a page, or it was attached under a tab as a frame or dedicated
// worker. Anything else, including the zero Ref, is Unknown and has no
// owner.
func TestRefOnlyFromProof(t *testing.T) {
	pages := tabref.Listed(map[string]string{"H": "", "A": ""})
	owners := map[string]tabref.Owner{"H": {Owner: "human"}}
	var zero tabref.Ref
	h := pages.Lookup("H")
	for name, c := range map[string]struct {
		r    tabref.Ref
		kind tabref.Kind
		tab  string
	}{
		"zero":                       {zero, tabref.Unknown, ""},
		"listed page":                {h, tabref.Page, "H"},
		"frame id not listed":        {pages.Lookup("OOPIF"), tabref.Unknown, ""},
		"empty id":                   {pages.Lookup(""), tabref.Unknown, ""},
		"iframe under a tab":         {tabref.ChildOf(h, "iframe"), tabref.Child, "H"},
		"worker under a frame":       {tabref.ChildOf(tabref.ChildOf(h, "iframe"), "worker"), tabref.Child, "H"},
		"service worker under a tab": {tabref.ChildOf(h, "service_worker"), tabref.Unknown, ""},
		"shared worker under a tab":  {tabref.ChildOf(h, "shared_worker"), tabref.Unknown, ""},
		"worklet under a tab":        {tabref.ChildOf(h, "auction_worklet"), tabref.Unknown, ""},
		"new type under a tab":       {tabref.ChildOf(h, "something_new"), tabref.Unknown, ""},
		"iframe under unknown":       {tabref.ChildOf(zero, "iframe"), tabref.Unknown, ""},
		"iframe under browser":       {tabref.ChildOf(tabref.BrowserTarget, "iframe"), tabref.Unknown, ""},
		"browser":                    {tabref.BrowserTarget, tabref.Browser, ""},
	} {
		if c.r.Kind() != c.kind || c.r.Tab() != c.tab {
			t.Errorf("%s: kind %v tab %q, want %v %q", name, c.r.Kind(), c.r.Tab(), c.kind, c.tab)
		}
		if c.tab == "" {
			if _, _, owned := pages.OwnerOf(owners, c.r); owned {
				t.Errorf("%s: names no tab, yet has an owner", name)
			}
		}
	}
	if o, _, owned := pages.OwnerOf(owners, tabref.ChildOf(h, "iframe")); !owned || o.Owner != "human" {
		t.Errorf("a frame of the person's tab is not the person's: %+v %v", o, owned)
	}
}

// TestOwnerOfFollowsOpeners: an unowned popup is its opener's owner's, up
// the chain; its own owner wins; loops end.
func TestOwnerOfFollowsOpeners(t *testing.T) {
	pages := tabref.Listed(map[string]string{"H": "", "P": "", "POP": "H", "POP2": "POP", "PPOP": "P", "FREE": "", "OWN": "H", "L1": "L2", "L2": "L1"})
	owners := map[string]tabref.Owner{"H": {Owner: "human"}, "P": {Owner: "agent:b", Private: true}, "OWN": {Owner: "agent:a"}}
	for _, c := range []struct {
		page, owner, via string
		private, ok      bool
	}{
		{"H", "human", "", false, true},
		{"POP", "human", "H", false, true},
		{"POP2", "human", "H", false, true},
		{"PPOP", "agent:b", "P", true, true},
		{"OWN", "agent:a", "", false, true},
		{"FREE", "", "", false, false},
		{"L1", "", "", false, false},
		{"GONE", "", "", false, false},
	} {
		o, via, ok := pages.OwnerOf(owners, pages.Lookup(c.page))
		if ok != c.ok || o.Owner != c.owner || via != c.via || o.Private != c.private {
			t.Errorf("%s: got %+v via %q ok %v", c.page, o, via, ok)
		}
	}
}

// TestLinked: a tab is linked to another principal's page it can script,
// up its opener chain or down through the pages it opened.
func TestLinked(t *testing.T) {
	pages := tabref.Listed(map[string]string{"H": "", "POP": "H", "A": "", "C": "A", "G": "C", "OWN": "", "MID": "H", "LOW": "MID"})
	owners := map[string]tabref.Owner{"H": {Owner: "human"}, "POP": {Owner: "agent:a"}, "G": {Owner: "human"}, "OWN": {Owner: "agent:a"},
		"LOW": {Owner: "agent:a"}}
	for _, c := range []struct {
		tab, me, want string
	}{
		{"POP", "agent:a", "H"}, // its opener is the person's
		{"LOW", "agent:a", "H"}, // up two
		{"A", "agent:a", "G"},   // opened C, which opened the person's G
		{"C", "agent:a", "G"},   // opened G
		{"OWN", "agent:a", ""},  // nothing linked
		{"H", "human", "LOW"},   // H opened POP and MID (which opened LOW), agent:a's
		{"H", "agent:a", ""},    // POP is agent:a's own
	} {
		page, _, ok := pages.Linked(owners, pages.Lookup(c.tab), c.me)
		if page != c.want || ok != (c.want != "") {
			t.Errorf("%s as %s: linked %q %v, want %q", c.tab, c.me, page, ok, c.want)
		}
	}
	if _, _, ok := pages.Linked(owners, pages.Lookup("NOPE"), "agent:a"); ok {
		t.Error("an unknown target is linked")
	}
}
