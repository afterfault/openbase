// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/publicsuffix"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/hostmatch"
	"github.com/afterfault/openbase/internal/store"
)

// Site memory. OpenBase sees every session of a project, so it remembers
// the pages its agents reached on each site, and when an agent lands on a
// missing page, an error page or a bot check, the navigate result lists
// pages on that site that worked, closest to what the agent asked for first.
// Agents otherwise guess URLs one by one.

// maxRemembered is how many remembered pages a result lists.
const maxRemembered = 5

// siteKey is how site memory files a URL: the host it keeps and the site
// it groups hosts under. A public name keeps its host name (no port) under
// its registrable domain (example.co.uk for a.b.example.co.uk). An IP
// address, localhost or other local name (a dev server reached through a
// tunnel) is its own site, port included, so two local apps stay apart. ok
// is false for anything but http and https.
func siteKey(u *url.URL) (host, site string, ok bool) {
	if u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", "", false
	}
	name := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if !hostmatch.IsIP(name) && strings.Contains(name, ".") {
		if d, err := publicsuffix.EffectiveTLDPlusOne(name); err == nil {
			return name, d, true
		}
	}
	local := strings.ToLower(u.Host)
	return local, local, true
}

// rememberable splits a loaded page's URL into what site memory keeps: host
// and path, without query string or fragment.
func rememberable(raw string) (host, path string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", false
	}
	host, _, ok = siteKey(u)
	path = u.EscapedPath()
	if path == "" {
		path = "/"
	}
	if !ok || len(path) > 500 {
		return "", "", false
	}
	return host, path, true
}

// rememberPage records a page the call's agent reached, unless the session's
// privacy setting is strict or it is a stealth session (a person's own
// browser).
func (k *call) rememberPage(ctx context.Context, r store.Session, j judged, title string) {
	if k.s.local != nil {
		return // site memory is the server's, per project
	}
	if !j.has || j.verdict != browser.VerdictOK || j.doc.Status < 200 || j.doc.Status > 299 || r.Observe.Stealth != nil {
		return
	}
	host, path, ok := rememberable(j.doc.URL)
	if !ok || k.strict(ctx) {
		return
	}
	project := k.c.project.ID
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := k.s.d.DB.RecordSitePage(ctx, project, host, path, clip(title, 200)); err != nil {
			k.s.log.Warn("could not remember a page", "error", err.Error())
		}
	}()
}

// recallPages lists remembered pages on the site of a page that did not work,
// for a navigate result, or "" when there are none.
func (k *call) recallPages(ctx context.Context, j judged, requested string) string {
	if k.s.local != nil {
		return ""
	}
	if !j.has || (j.verdict != browser.VerdictHTTPError && j.verdict != browser.VerdictChallenge) {
		return ""
	}
	target := requested
	if target == "" {
		target = j.doc.URL
	}
	u, err := url.Parse(target)
	if err != nil {
		return ""
	}
	host, site, ok := siteKey(u)
	if !ok {
		return ""
	}
	since := time.Time{}
	if days := k.s.d.Config.RetentionDays; days > 0 {
		since = time.Now().AddDate(0, 0, -days)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	pages, err := k.s.d.DB.SitePages(ctx, k.c.project.ID, site, since)
	if err != nil || len(pages) == 0 {
		return ""
	}
	best := rankPages(pages, host, u.EscapedPath(), u.RawQuery)
	if len(best) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("pages on " + site + " that this project's agents reached:")
	for _, p := range best {
		sb.WriteString("\n- " + u.Scheme + "://" + p.Host + p.Path)
		if p.Title != "" {
			sb.WriteString(" " + quoteTitle(p.Title))
		}
	}
	return sb.String()
}

func quoteTitle(t string) string { return "\"" + strings.ReplaceAll(clip(t, 80), "\"", "'") + "\"" }

// siteWords splits text into lowercase words of two or more letters or
// digits.
func siteWords(s string) []string {
	f := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	out := f[:0]
	for _, w := range f {
		if len([]rune(w)) >= 2 {
			out = append(out, w)
		}
	}
	return out
}

// rankPages orders remembered pages for a request: pages whose path and
// title share the most words with the requested path and query first, then
// pages on the requested host, then the most reached. The requested page
// itself is left out. Pages sharing no word are listed only when none does.
func rankPages(pages []store.SitePage, host, path, query string) []store.SitePage {
	want := map[string]bool{}
	for _, w := range siteWords(path + " " + query) {
		want[w] = true
	}
	type scored struct {
		p     store.SitePage
		score int
	}
	var all []scored
	matched := false
	for _, p := range pages {
		if p.Host == host && p.Path == path {
			continue
		}
		n := 0
		seen := map[string]bool{}
		for _, w := range siteWords(p.Path + " " + p.Title) {
			if want[w] && !seen[w] {
				seen[w] = true
				n++
			}
		}
		if n > 0 {
			matched = true
		}
		all = append(all, scored{p, n})
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.score != b.score {
			return a.score > b.score
		}
		if (a.p.Host == host) != (b.p.Host == host) {
			return a.p.Host == host
		}
		return a.p.Hits > b.p.Hits
	})
	var out []store.SitePage
	for _, s := range all {
		if matched && s.score == 0 {
			break
		}
		out = append(out, s.p)
		if len(out) == maxRemembered {
			break
		}
	}
	return out
}
