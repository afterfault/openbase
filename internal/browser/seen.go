// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"fmt"
	"strings"
)

// A site repeats its header, navigation and footer on every page, and an
// agent that reads three pages of it reads them three times. The compact
// view says a landmark it already showed is the same as before instead of
// listing it again: one line with the landmark's ref, which snapshot
// ref=<ref> reads whole. The refs the agent saw for its elements keep
// working: they are mapped to the elements of the new page (Tab.alias).

// sectionMin is the fewest lines a landmark must hold to be collapsed:
// shorter ones cost about as much as the line that replaces them.
const sectionMin = 3

// maxSections bounds the landmarks a tab remembers.
const maxSections = 256

// section is one landmark of a compact view: its header line, the ref of
// the landmark (0 if it has none) and the lines up to the next header.
type section struct {
	head string
	ref  int64
	body []string
}

// isHead reports whether a compact line is a landmark header ("== main ==").
// Page text is always quoted, so it cannot look like one.
func isHead(line string) bool {
	return strings.HasPrefix(line, "== ") && strings.HasSuffix(line, " ==")
}

// lineRef is the ref an element line of the compact view starts with
// ("[e42] link ..."), or 0.
func lineRef(line string) int64 {
	if !strings.HasPrefix(line, "[") {
		return 0
	}
	end := strings.IndexByte(line, ']')
	if end < 0 {
		return 0
	}
	id, err := ParseRef(line[1:end])
	if err != nil {
		return 0
	}
	return id
}

// stripRefs is a compact view's text with every ref left out, so two
// renderings of the same content on different documents compare equal.
func stripRefs(lines []string) string {
	var sb strings.Builder
	for _, l := range lines {
		if r := lineRef(l); r != 0 {
			l = "[]" + l[strings.IndexByte(l, ']')+1:]
		}
		// A cut list of links names its container: "(snapshot ref=e12 ...".
		if i := strings.Index(l, "ref="); i >= 0 {
			j := i + len("ref=")
			for j < len(l) && (l[j] == 'e' || l[j] == 'f' || l[j] >= '0' && l[j] <= '9') {
				j++
			}
			l = l[:i] + "ref=" + l[j:]
		}
		sb.WriteString(l)
		sb.WriteByte('\n')
	}
	return sb.String()
}

// splitSections cuts a compact view into the text before its first landmark
// and its landmarks; heads holds the landmark refs in the order their
// header lines were written.
func splitSections(text string, heads []int64) (pre []string, secs []section) {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	n := 0
	for _, l := range lines {
		if isHead(l) {
			s := section{head: l}
			if n < len(heads) {
				s.ref = heads[n]
			}
			n++
			secs = append(secs, s)
			continue
		}
		if len(secs) == 0 {
			pre = append(pre, l)
			continue
		}
		secs[len(secs)-1].body = append(secs[len(secs)-1].body, l)
	}
	return pre, secs
}

// sectionRefs are the refs of a landmark's element lines, in order.
func sectionRefs(body []string) []int64 {
	var out []int64
	for _, l := range body {
		if r := lineRef(l); r != 0 {
			out = append(out, r)
		}
	}
	return out
}

// seenBefore rewrites a compact view of the tab's page so a landmark the
// agent was shown before, with the same content, is one line. With collapse
// off (a snapshot of one part) it only records what the view showed. Both
// remember each landmark shown whole and the refs it showed.
func (b *Browser) seenBefore(t *Tab, text string, heads []int64, collapse bool) string {
	return b.seenView(t, text, heads, collapse, true)
}

// peekSeen is the view seenBefore would make, with nothing recorded: for
// a view that may not be shown.
func (b *Browser) peekSeen(t *Tab, text string, heads []int64) string {
	return b.seenView(t, text, heads, true, false)
}

func (b *Browser) seenView(t *Tab, text string, heads []int64, collapse, record bool) string {
	pre, secs := splitSections(text, heads)
	if len(secs) == 0 {
		return text
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if t.sections == nil || len(t.sections) > maxSections {
		t.sections = map[string][]int64{}
	}
	if t.alias == nil || len(t.alias) > maxRefs {
		t.alias = map[int64]int64{}
	}
	out := make([]string, 0, len(pre)+len(secs)*4)
	out = append(out, pre...)
	// An empty landmark that only holds the next one ("== contentinfo =="
	// then "== navigation Footer ==") shares its header line.
	prefix := ""
	for _, s := range secs {
		head := s.head
		if prefix != "" {
			head = "== " + prefix + " > " + strings.TrimPrefix(head, "== ")
			prefix = ""
		}
		if len(s.body) == 0 {
			prefix = strings.TrimSuffix(strings.TrimPrefix(s.head, "== "), " ==")
			continue
		}
		if len(s.body) < sectionMin || s.ref == 0 {
			out = append(out, head)
			out = append(out, s.body...)
			continue
		}
		key := stripRefs(append([]string{s.head}, s.body...))
		now := sectionRefs(s.body)
		shown, ok := t.sections[key]
		if !collapse || !ok || len(shown) != len(now) {
			if record {
				t.sections[key] = now
			}
			out = append(out, head)
			out = append(out, s.body...)
			continue
		}
		for i, old := range shown {
			if !record || old == now[i] {
				continue
			}
			if _, clash := t.refs[old]; clash {
				// Chromium reused the old node ID on this document: the
				// ref names the element there, not this one.
				continue
			}
			t.alias[old] = now[i]
		}
		what := fmt.Sprintf("%d lines", len(s.body))
		if len(now) > 0 {
			what = fmt.Sprintf("%d elements, their earlier refs still work", len(now))
		}
		out = append(out, fmt.Sprintf("%s same as before (%s; snapshot ref=%s lists it)", head, what, Ref(s.ref)))
	}
	if prefix != "" {
		out = append(out, "== "+prefix+" ==")
	}
	return strings.Join(out, "\n") + "\n"
}
