// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/atlas"
	"github.com/afterfault/openbase/internal/store"
)

func atlasEntry(kind, key string, data any) store.AtlasEntry {
	b, _ := json.Marshal(data)
	now := time.Now()
	return store.AtlasEntry{Kind: kind, Key: key, Data: b, Source: "observed", Confidence: 0.5, Hits: 1, VerifiedAt: now, ExpiresAt: now.Add(time.Hour)}
}

// The navigate note stays within five lines and leads with what saves the
// most turns.
func TestAtlasSummary(t *testing.T) {
	entries := []store.AtlasEntry{
		atlasEntry("affordance", "search:x", atlas.Affordance{Type: "search", Locator: `input[name="q"]`, Action: "/search", Method: "GET", Confirmed: "used"}),
		atlasEntry("affordance", "login:x", atlas.Affordance{Type: "login", Locator: "input#pw", Parts: map[string]string{"user": `input[name="email"]`, "password": "input#pw", "submit": `button[type="submit"]`}}),
		atlasEntry("affordance", "pagination:x", atlas.Affordance{Type: "pagination", Locator: `a[rel="next"]`}),
		atlasEntry("endpoint", "GET /api/search", atlas.Endpoint{Method: "GET", Path: "/api/search", Query: []string{"q"}, Auth: "none", Mime: "application/json"}),
		atlasEntry("limit", "429", atlas.Limit{Status: "429", Count: 2, SafePaceMs: 2000}),
		atlasEntry("skill", "login", atlas.Skill{Name: "login", Version: 2}),
	}
	lines := atlasSummary(entries, 4)
	if len(lines) != 4 {
		t.Fatalf("%d lines: %q", len(lines), lines)
	}
	got := strings.Join(lines, "\n")
	for _, want := range []string{"- skills: login v2", `- search: type into input[name="q"] (form GET /search); used before`,
		`- login: user input[name="email"], password input#pw, submit button[type="submit"]`, "- endpoints: GET /api/search?q (json)"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if lines := atlasSummary(entries[3:5], 4); len(lines) != 2 || !strings.Contains(lines[1], "keep 2s between page loads") {
		t.Fatalf("%q", lines)
	}
	listing := atlasListing("https://shop.test", entries, time.Now())
	for _, want := range []string{"affordances:", "endpoints:", "limits:", "skills:", "confidence 0.50", "verified <1m ago"} {
		if !strings.Contains(listing, want) {
			t.Errorf("listing lacks %q:\n%s", want, listing)
		}
	}
}
