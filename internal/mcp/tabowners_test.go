// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"errors"
	"reflect"
	"testing"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/store"
)

func TestHasTabArg(t *testing.T) {
	type embedded struct{ clickIn }
	for typ, want := range map[reflect.Type]bool{
		reflect.TypeFor[clickIn]():            true,
		reflect.TypeFor[tabsIn]():             true,
		reflect.TypeFor[*fillIn]():            true,
		reflect.TypeFor[embedded]():           true,
		reflect.TypeFor[annotationsIn]():      false,
		reflect.TypeFor[string]():             false,
		reflect.TypeFor[struct{ X string }](): false,
	} {
		if got := hasTabArg(typ); got != want {
			t.Errorf("%v: %v, want %v", typ, got, want)
		}
	}
}

// TestTabRequired: while tabs are owned, a call that names no tab would
// resolve the shared active tab again at each action, and could go on in a
// tab another client opened or switched to mid-call.
func TestTabRequired(t *testing.T) {
	b := new(browser.Browser)
	owned := []store.TabOwner{{PageID: "P1", Owner: "human"}}
	private := []store.TabOwner{{PageID: "P1", Owner: "agent:b", Private: true}}
	mine := []store.TabOwner{{PageID: "P1", Owner: "agent:a", Private: true}}
	for _, c := range []struct {
		name            string
		driving, tabArg bool
		tab             string
		owners          []store.TabOwner
		want            bool
	}{
		{"driving, no tab", true, true, "", owned, true},
		{"driving, a tab", true, true, "t2", owned, false},
		{"driving tool without a tab argument", true, false, "", owned, false},
		{"reading, no tab", false, true, "", owned, false},
		{"reading, no tab, another's private tab", false, true, "", private, true},
		{"reading, no tab, own private tab", false, true, "", mine, false},
		{"reading, a tab, another's private tab", false, true, "t1", private, false},
	} {
		k := &call{c: &conn{label: "a"}, driving: c.driving, tabArg: c.tabArg}
		err := k.tabRequired(c.owners, b, c.tab, "P9")
		var e *tabOwned
		if got := errors.As(err, &e) && e.code() == "tab_required"; got != c.want {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// TestEffectiveOwner follows window.opener links: a popup with no owner is
// its opener's owner's, up the chain, and an opener loop ends.
func TestEffectiveOwner(t *testing.T) {
	owners := []store.TabOwner{{PageID: "H", Owner: "human"}, {PageID: "P", Owner: "agent:b", Private: true}, {PageID: "OWN", Owner: "agent:a"}}
	tabs := []browser.Tab{
		{TargetID: "H"}, {TargetID: "P"}, {TargetID: "POP", Opener: "H"}, {TargetID: "POP2", Opener: "POP"},
		{TargetID: "PPOP", Opener: "P"}, {TargetID: "FREE"}, {TargetID: "OWN", Opener: "H"}, {TargetID: "L1", Opener: "L2"}, {TargetID: "L2", Opener: "L1"},
	}
	for _, c := range []struct {
		page, owner, via string
		private, ok      bool
	}{
		{"H", "human", "", false, true},
		{"POP", "human", "H", false, true},
		{"POP2", "human", "H", false, true},
		{"PPOP", "agent:b", "P", true, true},
		{"OWN", "agent:a", "", false, true}, // its own owner wins over its opener's
		{"FREE", "", "", false, false},
		{"L1", "", "", false, false},
		{"GONE", "", "", false, false},
	} {
		o, via, ok := effectiveOwner(owners, tabs, c.page)
		if ok != c.ok || o.Owner != c.owner || via != c.via || o.Private != c.private {
			t.Errorf("%s: got %+v via %q ok %v", c.page, o, via, ok)
		}
	}
}

// TestClaimInheritedTab: a popup with no owner row is its opener's owner's,
// so claiming it is claiming from that owner: never from a person, from
// another agent only by force. Before, only the popup's own row was read,
// so the person's popup was claimable, and then opener.location drove the
// person's tab.
func TestClaimInheritedTab(t *testing.T) {
	owners := []store.TabOwner{{PageID: "H", Owner: "human"}, {PageID: "B", Owner: "agent:b"}, {PageID: "A", Owner: "agent:a"}}
	tabs := []browser.Tab{{TargetID: "H"}, {TargetID: "POP", Opener: "H"}, {TargetID: "POP2", Opener: "POP"}, {TargetID: "B"}, {TargetID: "BPOP", Opener: "B"},
		{TargetID: "A"}, {TargetID: "APOP", Opener: "A"}, {TargetID: "FREE"}}
	for _, c := range []struct {
		page          string
		cur           *store.TabOwner
		force         bool
		refused, took bool
	}{
		{"POP", nil, false, true, false},
		{"POP", nil, true, true, false},
		{"POP2", nil, true, true, false},
		{"BPOP", nil, false, true, false},
		{"BPOP", nil, true, false, true},
		{"APOP", nil, false, false, false},
		{"FREE", nil, false, false, false},
		{"POP", &store.TabOwner{PageID: "POP", Owner: "agent:a"}, false, false, false},
		{"H", &store.TabOwner{PageID: "H", Owner: "human"}, true, true, false},
	} {
		forced, err := claimRefusal(c.cur, owners, tabs, c.page, "agent:a", c.force)
		if (err != nil) != c.refused || forced != c.took {
			t.Errorf("claim %s (force %v): forced %v, err %v", c.page, c.force, forced, err)
		}
	}
}

// TestTabRefusalLinks: a tab is not driven while another owner has a tab it
// can script through window.opener, up its opener chain or down through
// the pages it opened; reading still works. A page id that is no open tab
// is refused, not taken for an unowned tab.
func TestTabRefusalLinks(t *testing.T) {
	owners := []store.TabOwner{{PageID: "H", Owner: "human"}, {PageID: "POP", Owner: "agent:a"}, {PageID: "G", Owner: "human"}, {PageID: "SOLO", Owner: "agent:a"}}
	tabs := []browser.Tab{{TargetID: "H"}, {TargetID: "POP", Opener: "H"}, {TargetID: "A"}, {TargetID: "C", Opener: "A"}, {TargetID: "G", Opener: "C"},
		{TargetID: "SOLO"}}
	for _, c := range []struct {
		page, code, linked string
		driving            bool
	}{
		{"POP", "tab_linked", "H", true},
		{"POP", "", "", false},
		{"A", "tab_linked", "G", true},
		{"SOLO", "", "", true},
		{"H", "tab_owned_by_other", "", true},
	} {
		e, err := tabRefusal(owners, tabs, c.page, "agent:a", c.driving)
		if err != nil {
			t.Fatalf("%s: %v", c.page, err)
		}
		got, linked := "", ""
		if e != nil {
			got, linked = e.code(), e.linked
		}
		if got != c.code || linked != c.linked {
			t.Errorf("%s (driving %v): %q linked %q, want %q %q", c.page, c.driving, got, linked, c.code, c.linked)
		}
		// Stopping a page's script is driving, whatever the call was.
		if ok := stopAllowed(owners, tabs, c.page, "agent:a"); ok != (c.page == "SOLO") {
			t.Errorf("%s: its script may be stopped: %v", c.page, ok)
		}
	}
	if _, err := tabRefusal(owners, tabs, "OOPIF", "agent:a", true); err == nil {
		t.Error("a frame id was taken for a tab")
	}
}
