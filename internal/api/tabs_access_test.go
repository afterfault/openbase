// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"errors"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/tabref"
)

// TestLiveTabAccessFollowsOpeners: the live view resolves a tab's owner and
// privacy through the page that opened it, as the gateway and MCP do.
// Before, only a tab's own row was read, so the agent's own link sent input
// to, and got frames from, a popup of the person's tab or of another
// agent's private tab, and listed its URL.
func TestLiveTabAccessFollowsOpeners(t *testing.T) {
	owners := map[string]tabref.Owner{"H": {Owner: "human"}, "P": {Owner: "agent:b", Private: true}, "C": {Owner: "agent:b"}}
	pages := tabref.Listed(map[string]string{"H": "", "POP": "H", "P": "", "PPOP": "P", "FREE": "", "L": "", "C": "L"})
	holds, notHolds := func() (bool, error) { return true, nil }, func() (bool, error) { return false, nil }
	for _, c := range []struct {
		name, page      string
		agent           bool
		hold            func() (bool, error)
		refused, hidden string
	}{
		{"agent link, popup of the person's tab", "POP", true, notHolds, "tab_owned_by_other", ""},
		{"agent link, popup of a private tab", "PPOP", true, notHolds, "tab_owned_by_other", "tab_private"},
		{"agent link, a frame id", "OOPIF", true, notHolds, "tab_owner_unknown_target", "tab_owner_unknown_target"},
		{"agent link, tab that opened an owned tab", "L", true, notHolds, "tab_linked", ""},
		{"agent link, unowned tab", "FREE", true, notHolds, "", ""},
		{"person, popup of an agent's tab", "PPOP", false, notHolds, "tab_owned_by_other", ""},
		{"person holding control, popup of an agent's tab", "PPOP", false, holds, "", ""},
		{"person, popup of the person's tab", "POP", false, notHolds, "", ""},
	} {
		refused, hidden, err := liveTabAccess(owners, pages, c.page, c.agent, c.hold)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if code(refused) != c.refused || code(hidden) != c.hidden {
			t.Errorf("%s: refused %q, hidden %q; want %q, %q", c.name, refused, hidden, c.refused, c.hidden)
		}
	}
	if r, h, err := liveTabAccess(nil, pages, "OOPIF", true, notHolds); r != "" || h != "" || err != nil {
		t.Errorf("no owned tabs: %q %q %v", r, h, err)
	}
	if _, _, err := liveTabAccess(owners, pages, "PPOP", false, func() (bool, error) { return false, errors.New("db down") }); err == nil {
		t.Error("a failed control read must not pass")
	}
}

func code(why string) string {
	c, _, _ := strings.Cut(why, ":")
	return c
}
