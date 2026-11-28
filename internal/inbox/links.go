// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package inbox

import (
	"html"
	"net/url"
	"regexp"
	"strings"
)

const (
	maxLinks   = 200
	maxLinkLen = 4096
)

var (
	anchorRE  = regexp.MustCompile(`(?is)<(?:a|area)\b[^>]*>`)
	hrefRE    = regexp.MustCompile(`(?is)\bhref\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)
	textURLRE = regexp.MustCompile(`(?i)\bhttps?://[^\s<>"'\x60]+`)
)

// extractLinks returns http(s) links: anchor hrefs from the HTML body (with
// entities decoded) and then URLs in the text body, de-duplicated in order of
// appearance.
func extractLinks(htmlBody, text string) []string {
	out := []string{}
	seen := map[string]bool{}
	add := func(u string) {
		u = strings.TrimSpace(u)
		if len(out) >= maxLinks || len(u) > maxLinkLen || seen[u] || !webURL(u) {
			return
		}
		seen[u] = true
		out = append(out, u)
	}
	for _, tag := range anchorRE.FindAllString(htmlBody, -1) {
		if m := hrefRE.FindStringSubmatch(tag); m != nil {
			// Browsers drop tabs and newlines inside URLs.
			add(strings.Map(dropTabNewline, html.UnescapeString(m[1]+m[2]+m[3])))
		}
	}
	for _, u := range textURLRE.FindAllString(text, -1) {
		add(trimURL(u))
	}
	return out
}

func dropTabNewline(r rune) rune {
	if r == '\t' || r == '\n' || r == '\r' {
		return -1
	}
	return r
}

func webURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) && u.Host != ""
}

// trimURL drops sentence punctuation after a URL in prose, and closing
// brackets that have no opening partner inside the URL.
func trimURL(u string) string {
	for u != "" {
		last := u[len(u)-1]
		switch {
		case strings.IndexByte(".,;:!?*", last) >= 0:
		case last == ')' && strings.Count(u, "(") < strings.Count(u, ")"):
		case last == ']' && strings.Count(u, "[") < strings.Count(u, "]"):
		case last == '}' && strings.Count(u, "{") < strings.Count(u, "}"):
		default:
			return u
		}
		u = u[:len(u)-1]
	}
	return u
}
