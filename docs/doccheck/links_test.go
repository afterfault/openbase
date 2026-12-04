// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package doccheck

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

var (
	linkRe    = regexp.MustCompile(`!?\[(?:[^\[\]]|\[[^\[\]]*\])*\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)`)
	refDefRe  = regexp.MustCompile(`^\s{0,3}\[[^\]]+\]:\s*<?([^\s>]+)>?`)
	htmlRefRe = regexp.MustCompile(`(?i)<(?:a|img|source)\s[^>]*?(?:href|src)="([^"]+)"`)
	htmlIDRe  = regexp.MustCompile(`(?i)<[a-z]+\s[^>]*?(?:id|name)="([^"]+)"`)
	headingRe = regexp.MustCompile(`^ {0,3}#{1,6}\s+(.*?)\s*#*\s*$`)
	repoURLRe = regexp.MustCompile(`^https://github\.com/afterfault/openbase/(?:blob|tree)/main/([^#?]+)(#.*)?$`)
	mdLinkRe  = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	htmlTagRe = regexp.MustCompile(`<[^>]+>`)
)

// slug is the anchor GitHub gives a heading: lower case, punctuation other
// than - and _ dropped, spaces turned into -.
func slug(h string) string {
	h = mdLinkRe.ReplaceAllString(h, "$1")
	h = htmlTagRe.ReplaceAllString(h, "")
	var b strings.Builder
	for _, r := range strings.ToLower(h) {
		switch {
		case r == ' ':
			b.WriteRune('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// anchors lists every anchor a document defines: heading slugs (with -1,
// -2... for repeats) and HTML id and name attributes.
func (d *doc) anchors() map[string]bool {
	out := map[string]bool{}
	seen := map[string]int{}
	for i, l := range d.lines {
		if d.inCode[i] {
			continue
		}
		for _, m := range htmlIDRe.FindAllStringSubmatch(l, -1) {
			out[m[1]] = true
		}
		m := headingRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		s := slug(m[1])
		if n := seen[s]; n > 0 {
			out[s+"-"+strconv.Itoa(n)] = true
		} else {
			out[s] = true
		}
		seen[s]++
	}
	return out
}

// links returns each link target of a document outside code, with its line.
func (d *doc) links() (out []struct {
	line   int
	target string
}) {
	for i, l := range d.lines {
		if d.inCode[i] {
			continue
		}
		l = inlineCodeRe.ReplaceAllString(l, "")
		var targets []string
		for _, m := range linkRe.FindAllStringSubmatch(l, -1) {
			targets = append(targets, m[1])
		}
		if m := refDefRe.FindStringSubmatch(l); m != nil {
			targets = append(targets, m[1])
		}
		for _, m := range htmlRefRe.FindAllStringSubmatch(l, -1) {
			targets = append(targets, m[1])
		}
		for _, t := range targets {
			out = append(out, struct {
				line   int
				target string
			}{i + 1, t})
		}
	}
	return out
}

// TestDocLinks checks that every relative link in README.md and docs/
// names a file or directory that exists, and that every #anchor names a
// heading or id of the Markdown file it points into. Links to this
// repository's main branch on GitHub are checked the same way.
func TestDocLinks(t *testing.T) {
	docs := map[string]*doc{}
	load := func(p string) *doc {
		if d, ok := docs[p]; ok {
			return d
		}
		d := parseDoc(t, p)
		docs[p] = d
		return d
	}
	for _, f := range docFiles(t) {
		d := load(f)
		for _, l := range d.links() {
			target := l.target
			var rel, frag string
			if m := repoURLRe.FindStringSubmatch(target); m != nil {
				rel, frag = strings.TrimSuffix(m[1], "/"), strings.TrimPrefix(m[2], "#")
			} else {
				if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
					continue
				}
				rel, frag, _ = strings.Cut(target, "#")
				if i := strings.IndexByte(rel, '?'); i >= 0 {
					rel = rel[:i]
				}
				switch {
				case rel == "":
					rel = f
				case strings.HasPrefix(rel, "/"):
					rel = strings.TrimPrefix(rel, "/")
				default:
					rel = path.Join(path.Dir(f), rel)
				}
			}
			where := f + ":" + strconv.Itoa(l.line) + ": link " + target
			if rel == ".." || strings.HasPrefix(rel, "../") {
				t.Errorf("%s: points outside the repository", where)
				continue
			}
			st, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(rel)))
			if err != nil {
				t.Errorf("%s: %s does not exist", where, rel)
				continue
			}
			if frag == "" || st.IsDir() || !strings.HasSuffix(rel, ".md") {
				continue
			}
			if !load(rel).anchors()[frag] {
				t.Errorf("%s: %s has no heading or id for #%s", where, rel, frag)
			}
		}
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Which browser":                     "which-browser",
		"`openbase b`: browse commands":     "openbase-b-browse-commands",
		"Sessions: who sees which tabs":     "sessions-who-sees-which-tabs",
		"1. Install (macOS, Linux)":         "1-install-macos-linux",
		"[Local mode](local-mode.md) notes": "local-mode-notes",
		"snake_case and CI/CD":              "snake_case-and-cicd",
	} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}
