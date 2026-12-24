// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// pageState is a tab's page as the agent last saw it, from its last
// snapshot or change report. The next change report is measured against it.
type pageState struct {
	doc        int // the tab's document count when it was taken
	url, title string
	nodes      map[int64]seenNode
	order      []int64 // node refs in document order
	texts      []seenText
	lines      []seenLine // the page's other text, in document order
}

// seenLine is a piece of page text a change report shows when it is new: a
// price, a result row, an error next to a field.
type seenLine struct {
	before      int // how many of order come before it
	where, text string
}

// seenNode is an element as change reports compare it.
type seenNode struct {
	role, name   string
	props, value string // as a snapshot line shows them
	where        string // the innermost landmark around it, as a label
}

// seenText is text a change report watches: a live region's (key is its
// ref, label its role and ref) or a line that reads like a result count
// (key 0).
type seenText struct {
	key                int64
	label, where, text string
}

// liveRoles announce their changes to screen readers; a change report
// shows their new text.
var liveRoles = map[string]bool{"status": true, "alert": true, "log": true, "marquee": true, "timer": true}

// countText matches text that reads like a result count: "37 results",
// "Showing 1-20 of 400", "No matches".
var countText = regexp.MustCompile(`(?i)\b\d[\d,.]*\+?\s+(results?|items?|products?|matches|hits|listings|entries|records|rows|jobs|homes|properties|reviews|articles|posts|courses|hotels|flights|stays|found)\b|\bof\s+\d[\d,.]*\b|\bno\s+(results|matches|items|products)\b`)

// isLandmark reports a node that outlines and change reports group by: a
// landmark, or a region with a name.
func isLandmark(role, name string) bool { return landmarks[role] && (role != "region" || name != "") }

// markLabel names a landmark as outlines and change reports print it.
func markLabel(n *axNode, role, name string) string {
	s := role
	if name != "" {
		s += " " + quote(name, 60)
	}
	if n.Backend > 0 {
		s += " [ref=" + Ref(n.Backend) + "]"
	}
	return s
}

// nodeProps is an element's state as a snapshot line shows it, without
// focus, which moves with every action.
func nodeProps(n *axNode) string {
	if len(n.Properties) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, want := range shownProps {
		if want == "focused" {
			continue
		}
		for _, p := range n.Properties {
			if p.Name != want || p.Value == nil {
				continue
			}
			switch v := p.Value.str(); v {
			case "false", "":
			case "true":
				sb.WriteString(" [")
				sb.WriteString(want)
				sb.WriteByte(']')
			default:
				sb.WriteString(" [")
				sb.WriteString(want)
				sb.WriteByte('=')
				sb.WriteString(v)
				sb.WriteByte(']')
			}
		}
	}
	return sb.String()
}

func liveProp(n *axNode) bool {
	for _, p := range n.Properties {
		if p.Name == "live" && p.Value != nil {
			if v := p.Value.str(); v == "polite" || v == "assertive" {
				return true
			}
		}
	}
	return false
}

// textOf is the visible text under n, cut at about 200 characters.
func textOf(t *axTree, n *axNode) string {
	var parts []string
	size := 0
	var visit func(n *axNode)
	visit = func(n *axNode) {
		if n == nil || size > 200 {
			return
		}
		if n.Role.str() == "StaticText" {
			if s := strings.TrimSpace(n.Name.str()); s != "" {
				parts = append(parts, s)
				size += len(s)
			}
			return
		}
		for _, id := range n.ChildIDs {
			visit(t.nodes[id])
		}
	}
	visit(n)
	return strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
}

// see records what a change report compares in a tree: the elements a
// snapshot gives refs to, landmarks, live regions and result counts.
func see(t *axTree) *pageState {
	capHint := max(len(t.order)/2, 16)
	s := &pageState{nodes: make(map[int64]seenNode, capHint), order: make([]int64, 0, capHint)}
	// shown is the name and value of the element around n that a report
	// lists: text that repeats them is left out.
	var visit func(n *axNode, where, parent, shown string, live bool)
	visit = func(n *axNode, where, parent, shown string, live bool) {
		if n == nil {
			return
		}
		if !n.Ignored {
			role, name := n.Role.str(), strings.TrimSpace(n.Name.str())
			switch role {
			case "InlineTextBox", "LineBreak", "ListMarker":
				return
			case "StaticText":
				if !live && name != "" && len(name) <= 160 && !strings.Contains(parent, name) && countText.MatchString(name) {
					s.texts = append(s.texts, seenText{where: where, text: name})
				} else if !live && strings.ContainsFunc(name, wordRune) && !strings.Contains(shown, name) {
					s.lines = append(s.lines, seenLine{before: len(s.order), where: where, text: name})
				}
				return
			}
			if n.Backend > 0 && n != t.root && (interactiveRoles[role] || isLandmark(role, name) || liveRoles[role]) {
				if _, dup := s.nodes[n.Backend]; !dup {
					value := ""
					if v := n.Value.str(); v != "" && role != "link" {
						value = v
					}
					s.nodes[n.Backend] = seenNode{role: role, name: name, props: nodeProps(n), value: value, where: where}
					s.order = append(s.order, n.Backend)
				}
				if v := n.Value.str(); name != "" || v != "" {
					shown = name + " " + v
				}
			}
			if !live && n.Backend > 0 && (liveRoles[role] || liveProp(n)) {
				text := name
				if text == "" {
					text = textOf(t, n)
				}
				s.texts = append(s.texts, seenText{key: n.Backend, label: role + " [ref=" + Ref(n.Backend) + "]", where: where, text: text})
				live = true
			}
			if isLandmark(role, name) {
				where = markLabel(n, role, name)
			}
			if name != "" && n != t.root {
				parent = name
			}
		}
		for _, id := range n.ChildIDs {
			visit(t.nodes[id], where, parent, shown, live)
		}
	}
	visit(t.root, "", "", "", false)
	return s
}

// wordRune tells text from decoration: bullets, arrows and separators say
// nothing on their own.
func wordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Sc, r)
}

// newLines are the lines of now whose text old did not have, or had fewer
// times. Pieces that follow each other with no element between them ("$",
// "18", "with code") are joined.
func (now *pageState) newLines(old *pageState) []seenLine {
	had := make(map[string]int, len(old.lines))
	for _, l := range old.lines {
		had[l.text]++
	}
	var out []seenLine
	last := -2 // the index in now.lines of the last new line
	for i, l := range now.lines {
		if had[l.text] > 0 {
			had[l.text]--
			continue
		}
		if n := len(out) - 1; last == i-1 && n >= 0 && out[n].before == l.before && out[n].where == l.where && len(out[n].text)+len(l.text) < 200 {
			out[n].text += " " + l.text
		} else {
			out = append(out, l)
		}
		last = i
	}
	return out
}

// line prints an element as a change report lists it: like a snapshot line.
func (n seenNode) line(ref int64) string {
	s := n.role
	if n.name != "" {
		s += " " + quote(n.name, 100)
	}
	s += n.props + " [ref=" + Ref(ref) + "]"
	if n.value != "" {
		s += ": " + quote(n.value, 80)
	}
	return s
}

// changes reports what differs between old and now in at most limit bytes:
// the URL and title, dialogs, live region and result count text, and the
// elements added, removed or changed and the new text, grouped by landmark.
func (now *pageState) changes(old *pageState, limit int) string {
	var head []string
	if now.url != old.url {
		head = append(head, "url: "+clipRunes(now.url, 200)+" (was "+clipRunes(old.url, 120)+")")
	}
	if now.title != old.title {
		head = append(head, "title: "+quote(now.title, 120)+" (was "+quote(old.title, 80)+")")
	}

	// An element whose node was replaced by one with the same role, name,
	// state and place was only re-rendered; its old ref still finds it.
	gone := make(map[seenNode][]int64)
	for _, id := range old.order {
		if _, ok := now.nodes[id]; !ok {
			k := old.nodes[id]
			gone[k] = append(gone[k], id)
		}
	}
	rerendered := map[int64]bool{}
	added := map[int64]bool{}
	for _, id := range now.order {
		if _, ok := old.nodes[id]; ok {
			continue
		}
		k := now.nodes[id]
		if ids := gone[k]; len(ids) > 0 {
			rerendered[ids[0]] = true
			gone[k] = ids[1:]
			continue
		}
		added[id] = true
	}

	type group struct {
		where   string
		lines   []string
		removed []string
	}
	var groups []*group
	byWhere := map[string]*group{}
	get := func(w string) *group {
		if g := byWhere[w]; g != nil {
			return g
		}
		g := &group{where: w}
		byWhere[w] = g
		groups = append(groups, g)
		return g
	}
	dialog := func(role string) bool { return role == "dialog" || role == "alertdialog" }
	// A <select> whose value changed says which option is chosen: the
	// options whose selected state changed with it would repeat it.
	picked := false
	for _, id := range now.order {
		if o, ok := old.nodes[id]; ok && !added[id] && now.nodes[id].role == "combobox" && o.value != now.nodes[id].value {
			picked = true
			break
		}
	}
	lines := now.newLines(old)
	text := func(upTo int) {
		for len(lines) > 0 && lines[0].before <= upTo {
			g := get(lines[0].where)
			g.lines = append(g.lines, "+ text "+quote(lines[0].text, 200))
			lines = lines[1:]
		}
	}
	for i, id := range now.order {
		text(i)
		n := now.nodes[id]
		if o, ok := old.nodes[id]; picked && ok && n.role == "option" && o.name == n.name && o.value == n.value {
			continue
		}
		if added[id] {
			if dialog(n.role) {
				head = append(head, "opened: "+n.line(id))
				continue
			}
			get(n.where).lines = append(get(n.where).lines, "+ "+n.line(id))
			continue
		}
		o, ok := old.nodes[id]
		if !ok || o == n {
			continue
		}
		var was []string
		if o.name != n.name {
			was = append(was, quote(o.name, 60))
		}
		if o.props != n.props && o.props != "" {
			was = append(was, strings.TrimSpace(o.props))
		}
		if o.value != n.value {
			was = append(was, quote(o.value, 60))
		}
		line := "~ " + n.line(id)
		if len(was) > 0 {
			line += " (was " + strings.Join(was, " ") + ")"
		}
		get(n.where).lines = append(get(n.where).lines, line)
	}
	text(len(now.order))
	for _, id := range old.order {
		if _, ok := now.nodes[id]; ok || rerendered[id] {
			continue
		}
		n := old.nodes[id]
		if dialog(n.role) {
			head = append(head, "closed: "+n.line(id))
			continue
		}
		get(n.where).removed = append(get(n.where).removed, "- "+n.line(id))
	}

	// Live regions and result counts.
	was := map[int64]string{}
	for _, t := range old.texts {
		if t.key != 0 {
			was[t.key] = t.text
		}
	}
	for _, t := range now.texts {
		if t.key == 0 {
			continue
		}
		if w, ok := was[t.key]; !ok && t.text != "" {
			head = append(head, t.label+": "+quote(t.text, 200))
		} else if ok && w != t.text {
			head = append(head, t.label+": "+quote(t.text, 200)+" (was "+quote(w, 80)+")")
		}
	}
	count := map[string]int{}
	for _, t := range old.texts {
		if t.key == 0 {
			count[t.where+"\x00"+t.text]++
		}
	}
	var newer []seenText
	for _, t := range now.texts {
		if t.key != 0 {
			continue
		}
		if k := t.where + "\x00" + t.text; count[k] > 0 {
			count[k]--
		} else {
			newer = append(newer, t)
		}
	}
	var older []seenText
	for _, t := range old.texts {
		if k := t.where + "\x00" + t.text; t.key == 0 && count[k] > 0 {
			count[k]--
			older = append(older, t)
		}
	}
	for _, t := range newer {
		line := "text: " + quote(t.text, 160)
		if t.where != "" {
			line += " in " + t.where
		}
		for i, o := range older {
			if o.where == t.where {
				line += " (was " + quote(o.text, 80) + ")"
				older = append(older[:i], older[i+1:]...)
				break
			}
		}
		head = append(head, line)
	}
	for _, o := range older {
		head = append(head, "text gone: "+quote(o.text, 80))
	}

	var sb strings.Builder
	sb.WriteString("changes:\n")
	left := 0
	put := func(s string) bool {
		if sb.Len()+len(s)+1 > limit {
			return false
		}
		sb.WriteString(s + "\n")
		return true
	}
	for i, h := range head {
		if !put(h) {
			left += len(head) - i
			break
		}
	}
	for _, g := range groups {
		items := g.lines
		if len(g.removed) > 4 {
			items = append(items, g.removed[:3]...)
			items = append(items, "- … and "+strconv.Itoa(len(g.removed)-3)+" more removed")
		} else {
			items = append(items, g.removed...)
		}
		if len(items) == 0 {
			continue
		}
		title := "in " + g.where + ":"
		if g.where == "" {
			title = "outside landmarks:"
		}
		if left > 0 || sb.Len()+len(title)+len(items[0])+5 > limit {
			left += len(items)
			continue
		}
		put(title)
		for i, it := range items {
			if left > 0 || !put("  "+it) {
				left += len(items) - i
				break
			}
		}
	}
	if sb.Len() == len("changes:\n") && left == 0 {
		if gone := old.newLines(now); len(gone) > 0 {
			return "changes:\ntext gone: " + quote(gone[0].text, 200)
		}
		return "no change on the page"
	}
	if left > 0 {
		fmt.Fprintf(&sb, "… and %d more changes; call snapshot (find=<text> searches the page)\n", left)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// outlineEntry is a landmark, or on a page with few landmarks a heading, as
// an outline lists it.
type outlineEntry struct {
	depth   int
	label   string
	ref     int64
	count   int // elements inside it
	heading bool
}

// outline lists the landmarks under start with how many elements each
// holds, and the headings (levels 1 to 3) where the page has fewer than
// two landmarks. total is the number of elements under start.
func outline(t *axTree, start *axNode) (entries []outlineEntry, total int) {
	var open []int
	var visit func(n *axNode)
	visit = func(n *axNode) {
		if n == nil {
			return
		}
		pushed := false
		if !n.Ignored {
			role, name := n.Role.str(), strings.TrimSpace(n.Name.str())
			switch role {
			case "StaticText", "InlineTextBox", "LineBreak", "ListMarker":
				return
			}
			if n.Backend > 0 && interactiveRoles[role] {
				total++
				for _, i := range open {
					entries[i].count++
				}
			}
			switch {
			case n.Backend > 0 && isLandmark(role, name):
				entries = append(entries, outlineEntry{depth: len(open), label: markLabel(n, role, name), ref: n.Backend})
				open = append(open, len(entries)-1)
				pushed = true
			case n.Backend > 0 && role == "heading" && headingLevel(n) <= 3:
				entries = append(entries, outlineEntry{depth: len(open), label: "heading " + quote(name, 80) + " [ref=" + Ref(n.Backend) + "]", ref: n.Backend, heading: true})
			}
		}
		for _, id := range n.ChildIDs {
			visit(t.nodes[id])
		}
		if pushed {
			open = open[:len(open)-1]
		}
	}
	visit(start)
	marks := 0
	for _, e := range entries {
		if !e.heading {
			marks++
		}
	}
	if marks >= 2 {
		kept := entries[:0]
		for _, e := range entries {
			if !e.heading {
				kept = append(kept, e)
			}
		}
		entries = kept
	}
	return entries, total
}

func elements(n int) string {
	if n == 1 {
		return "1 element"
	}
	return strconv.Itoa(n) + " elements"
}

func headingLevel(n *axNode) int {
	for _, p := range n.Properties {
		if p.Name == "level" && p.Value != nil {
			if l, err := strconv.Atoi(p.Value.str()); err == nil {
				return l
			}
		}
	}
	return 2
}

// Where a landmark stands in a snapshot cut at its budget.
const (
	markNotShown = iota
	markPartly
	markShown
)

// outlineText prints entries in at most limit bytes. With shown, each
// landmark also says whether the snapshot below it shows it.
func outlineText(entries []outlineEntry, shown map[int64]int, limit int) string {
	var sb strings.Builder
	for i, e := range entries {
		line := strings.Repeat("  ", e.depth) + "- " + e.label
		if !e.heading {
			line += ": " + elements(e.count)
			if shown != nil {
				line += [...]string{" (not shown)", " (partly shown)", " (shown)"}[shown[e.ref]]
			}
		}
		if sb.Len()+len(line)+1 > limit {
			fmt.Fprintf(&sb, "… and %d more; find=<text> searches them\n", len(entries)-i)
			break
		}
		sb.WriteString(line + "\n")
	}
	return sb.String()
}

// pageOutline is what a change report says about a new document: its
// landmarks with refs and sizes, so the agent knows what to read.
func pageOutline(t *axTree, limit int) string {
	entries, total := outline(t, t.root)
	head := "new page, " + elements(total)
	if len(entries) == 0 {
		return head + ", no landmarks or headings: snapshot reads it"
	}
	head += "; outline (snapshot ref=<ref> reads a part, find=<text> searches the page):\n"
	return strings.TrimRight(head+outlineText(entries, nil, limit-len(head)), "\n")
}

// smallPageMax is the most a new document's compact view may take for a
// change report to show it whole instead of an outline: a sign-in form or a
// confirmation page then needs no snapshot call.
const smallPageMax = 2000

// smallPageSeen is how many times smallPageMax a new document's compact
// view may take before landmarks seen on earlier pages are collapsed.
const smallPageSeen = 4

// smallPage renders a new document's view (compact, or the full snapshot
// format) when it fits in limit bytes; in the compact view, once landmarks
// the agent saw on an earlier page are cut to a line each (seen.go).
func (b *Browser) smallPage(ctx context.Context, t *Tab, tree *axTree, limit int, compact bool) (string, bool) {
	if tree.root == nil {
		return "", false
	}
	b.mu.Lock()
	base, _ := url.Parse(t.URL)
	b.mu.Unlock()
	room := limit
	if compact {
		// A page that repeats a long header and footer around a short main
		// part can still be shown whole once those are cut.
		room = limit * smallPageSeen
	}
	r := &renderer{b: b, ctx: ctx, tab: t, max: room, compact: compact, hrefs: true, base: base, marks: map[int64]int{}}
	for _, id := range tree.root.ChildIDs {
		r.walk(tree, tree.nodes[id], 0, "")
	}
	r.flush()
	if r.truncated || r.sb.Len() == 0 {
		return "", false
	}
	text := r.sb.String()
	if compact {
		if len(text) > limit {
			if text = b.peekSeen(t, text, r.heads); len(text) > limit {
				return "", false
			}
		}
		text = b.seenBefore(t, r.sb.String(), r.heads, true)
	}
	_, total := outline(tree, tree.root)
	return "new page, " + elements(total) + ":\n" + strings.TrimRight(text, "\n"), true
}

// keep makes tree the page the tab's next change report is measured
// against, and returns the one it replaces.
func (b *Browser) keep(t *Tab, tree *axTree) (old, now *pageState) {
	now = see(tree)
	b.mu.Lock()
	defer b.mu.Unlock()
	now.doc, now.url, now.title = t.docs, t.URL, t.Title
	old, t.seen = t.seen, now
	return old, now
}

// Seq is the browser's request counter, to pass to Changes.
func (b *Browser) Seq() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seq
}

// Baseline makes sure the tab has a page to measure the next change report
// against, reading the page only when it has none for the current document.
func (b *Browser) Baseline(ctx context.Context, tabID string) {
	t, err := b.acquire(ctx, tabID)
	if err != nil {
		return
	}
	defer b.release(t)
	b.mu.Lock()
	ok := t.seen != nil && t.seen.doc == t.docs
	b.mu.Unlock()
	if ok {
		return
	}
	if tree, err := b.pageTree(ctx, t); err == nil {
		b.keep(t, tree)
	}
}

// quiet waits, up to limit, for the fetches and XHRs the tab started after
// request seq to finish, then briefly for the page to render what they
// brought, so a change report includes it. A page often starts its fetch a
// moment after the action (in an event handler or a timer), and the browser
// reports the request after that, so when nothing has started yet it waits
// up to quietGrace for something to start before calling the page quiet.
func (b *Browser) quiet(ctx context.Context, t *Tab, seq int64, navs int, limit time.Duration) {
	start := time.Now()
	deadline := start.Add(limit)
	// The grace counts from the end of the action when Settle saw it: the
	// time Settle spent watching the DOM is part of it.
	graceFrom := start
	grace := quietGrace
	b.mu.Lock()
	if t.search {
		// A search box: pages search a moment after the last key.
		grace = searchGrace
		t.search = false
	}
	if a := t.actedAt; !a.IsZero() && start.Sub(a) < settleCap+grace {
		graceFrom = a
	}
	b.mu.Unlock()
	waited := false
	for {
		b.mu.Lock()
		busy := false
		for _, r := range b.pending {
			if r.Tab == t.ID && r.Seq > seq && (r.Type == "XHR" || r.Type == "Fetch") {
				busy = true
				break
			}
		}
		started := b.seq > seq
		navigating := t.navs != navs
		b.mu.Unlock()
		if time.Now().After(deadline) || ctx.Err() != nil || navigating {
			break
		}
		if !busy && (waited || started || time.Since(graceFrom) >= grace) {
			break
		}
		waited = waited || busy
		time.Sleep(10 * time.Millisecond)
	}
	if waited {
		time.Sleep(50 * time.Millisecond)
	}
}

// quietGrace is how long after an action a change report waits for a
// request to start when the action has started none yet: pages often fetch
// from a timer a moment after a click. Every action that starts no request
// pays it, so it is short; a debounced search box (hundreds of ms) is not
// waited for.
const quietGrace = 60 * time.Millisecond

// searchGrace is quietGrace after text was put into a search box, whose
// page usually searches 200 to 300 ms after the last key (a debounce). The
// fixed waits before gave such a search about 350 ms to start.
const searchGrace = 400 * time.Millisecond

// emptyPageWait is how long the report on a new page waits for a page with
// nothing on it to draw something.
const emptyPageWait = 3 * time.Second

// emptyTree reports a page that shows no element and no text yet.
func emptyTree(t *axTree) bool {
	for _, n := range t.order {
		if n.Ignored || n == t.root {
			continue
		}
		if role := n.Role.str(); interactiveRoles[role] || role == "Iframe" || role == "StaticText" || role == "image" || role == "img" {
			return false
		}
	}
	return true
}

// Changes reports, in at most limit bytes, what changed on a tab since its
// last snapshot or change report, after waiting for the fetches started
// after request seq (from Seq). The refs it shows work like a snapshot's.
// On a new document, or a tab never read, it shows the page whole when it is
// small (in the compact view if compact) and outlines it otherwise.
func (b *Browser) Changes(ctx context.Context, tabID string, seq int64, limit int, compact bool) (string, error) {
	t, err := b.acquire(ctx, tabID)
	if err != nil {
		return "", err
	}
	defer b.release(t)
	// A navigation that starts after the action settled, or after this
	// report started when none did, is waited for.
	b.mu.Lock()
	navs := t.navs
	if t.settled {
		navs, t.settled = t.settledNavs, false
	}
	b.mu.Unlock()
	b.quiet(ctx, t, seq, navs, 2*time.Second)
	b.mu.Lock()
	late := t.navs != navs
	b.mu.Unlock()
	if late {
		// The page started a navigation after Settle returned (once a fetch
		// answered, or from a timer): report the page it lands on.
		b.committed(ctx, t, 10*time.Second)
		if _, err := b.waitLoad(ctx, t, 10*time.Second); err != nil {
			return "", err
		}
	}
	tree, err := b.pageTree(ctx, t)
	if err != nil {
		return "", err
	}
	b.mu.Lock()
	fresh := t.seen == nil || t.seen.doc != t.docs
	web := strings.HasPrefix(t.URL, "http")
	b.mu.Unlock()
	if fresh && web {
		// An app's page is empty until its scripts have drawn it.
		for until := time.Now().Add(emptyPageWait); emptyTree(tree) && time.Now().Before(until) && ctx.Err() == nil; {
			time.Sleep(100 * time.Millisecond)
			next, err := b.pageTree(ctx, t)
			if err != nil {
				break
			}
			tree = next
		}
	}
	b.remember(t, treeRefs(tree))
	old, now := b.keep(t, tree)
	if old == nil || old.doc != now.doc {
		if page, ok := b.smallPage(ctx, t, tree, max(limit, smallPageMax), compact); ok {
			return page, nil
		}
		return pageOutline(tree, limit), nil
	}
	report := now.changes(old, limit)
	b.mu.Lock()
	frames := t.oop != nil && len(t.oop.frames) > 0
	b.mu.Unlock()
	if frames && report == "no change on the page" {
		// The action's fetches and rendering are watched in the page, not
		// in a frame of another process, whose change can come later.
		report = "no change seen on the page; one inside its cross-site frames can be missed (take a snapshot to see them)"
	}
	return report, nil
}
