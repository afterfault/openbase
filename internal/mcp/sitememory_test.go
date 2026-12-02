// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"net/url"
	"testing"

	"github.com/afterfault/openbase/internal/store"
)

func TestSiteKey(t *testing.T) {
	for raw, want := range map[string][2]string{
		"https://www.example.co.uk/a?b=1": {"www.example.co.uk", "example.co.uk"},
		"https://WebApps.AKC.org/event":   {"webapps.akc.org", "akc.org"},
		"http://10.1.2.3:8080/x":          {"10.1.2.3:8080", "10.1.2.3:8080"},
		"http://localhost:3000/":          {"localhost:3000", "localhost:3000"},
	} {
		u, _ := url.Parse(raw)
		host, site, ok := siteKey(u)
		if !ok || host != want[0] || site != want[1] {
			t.Errorf("%s: %q %q %v, want %q", raw, host, site, ok, want)
		}
	}
	for _, raw := range []string{"data:text/html,x", "file:///etc/passwd", "about:blank"} {
		u, _ := url.Parse(raw)
		if _, _, ok := siteKey(u); ok {
			t.Errorf("%s is filed", raw)
		}
	}
	if host, path, ok := rememberable("https://shop.example.com/cart?token=secret#x"); !ok || host != "shop.example.com" || path != "/cart" {
		t.Fatalf("rememberable kept %q %q %v", host, path, ok)
	}
}

func TestRankPages(t *testing.T) {
	pages := []store.SitePage{
		{Host: "www.akc.org", Path: "/", Title: "American Kennel Club", Hits: 9},
		{Host: "www.akc.org", Path: "/news/public-relations", Title: "Press releases", Hits: 2},
		{Host: "webapps.akc.org", Path: "/event-search/", Title: "Event search", Hits: 1},
		{Host: "www.akc.org", Path: "/press-release", Title: "", Hits: 1},
	}
	got := rankPages(pages, "www.akc.org", "/press-release", "")
	if len(got) != 1 || got[0].Path != "/news/public-relations" {
		t.Fatalf("press release: %+v", got)
	}
	got = rankPages(pages, "www.akc.org", "/events", "q=search")
	if len(got) == 0 || got[0].Host != "webapps.akc.org" {
		t.Fatalf("event search on another host: %+v", got)
	}
	// Nothing shares a word: the most reached pages of the host come first.
	got = rankPages(pages, "www.akc.org", "/zzz", "")
	if len(got) != 4 || got[0].Path != "/" {
		t.Fatalf("fallback: %+v", got)
	}
}
