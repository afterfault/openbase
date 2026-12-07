// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type axValue struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
	s     string
	hasS  bool
}

// UnmarshalJSON decodes value directly into a cached string once when the
// accessibility tree arrives, avoiding thousands of repeated json.Unmarshal
// calls (and error allocations on booleans/numbers) while walking the tree.
func (v *axValue) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type  string          `json:"type"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	v.Type = raw.Type
	v.s = decodeAXScalar(raw.Value)
	v.hasS = true
	return nil
}

func decodeAXScalar(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if b[0] == '"' && len(b) >= 2 && b[len(b)-1] == '"' {
		inner := b[1 : len(b)-1]
		if bytes.IndexByte(inner, '\\') < 0 {
			return string(inner)
		}
		var s string
		if json.Unmarshal(b, &s) == nil {
			return s
		}
	}
	return string(b)
}

// linkURL is a link's target. Chromium reports it as the node's value or,
// in newer versions, only as its url property.
func linkURL(n *axNode, role string) string {
	if role != "link" {
		return ""
	}
	if v := n.Value.str(); v != "" {
		return v
	}
	for _, p := range n.Properties {
		if p.Name == "url" && p.Value != nil {
			return p.Value.str()
		}
	}
	return ""
}

// hrefMax is how much of a link's URL a snapshot shows, and queryMax how
// much of its query string.
const (
	hrefMax  = 100
	queryMax = 40
)

// href is a link's URL as a snapshot shows it, kept short because a page
// can have hundreds of links: a link to the page's own site prints as its
// path, others without the https:// prefix; query strings are clipped and
// fragments dropped (a link within the page prints as #fragment), and the
// whole is clipped too, which keeps tracking URLs from filling the snapshot.
func href(raw string, base *url.URL) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return clipRunes(strings.TrimPrefix(raw, "https://"), hrefMax)
	}
	sameSite := base != nil && strings.EqualFold(u.Host, base.Host) && u.Scheme == base.Scheme
	if sameSite && u.Fragment != "" && u.EscapedPath() == base.EscapedPath() && u.RawQuery == base.RawQuery {
		return clipRunes("#"+u.Fragment, hrefMax)
	}
	var s string
	switch {
	case sameSite:
		s = u.EscapedPath()
		if s == "" {
			s = "/"
		}
	case u.Scheme == "https":
		s = u.Host + u.EscapedPath()
	default:
		s = u.Scheme + "://" + u.Host + u.EscapedPath()
	}
	if u.RawQuery != "" {
		s += "?" + clipRunes(u.RawQuery, queryMax)
	}
	return clipRunes(s, hrefMax)
}

func clipRunes(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	k, cut := 0, 0
	for i := range s {
		switch k {
		case n - 1:
			cut = i
		case n:
			return s[:cut] + "…"
		}
		k++
	}
	return s
}

func (v *axValue) str() string {
	if v == nil {
		return ""
	}
	if v.hasS {
		return v.s
	}
	return decodeAXScalar(v.Value)
}

type axNode struct {
	NodeID     string   `json:"nodeId"`
	Ignored    bool     `json:"ignored"`
	Role       *axValue `json:"role"`
	Name       *axValue `json:"name"`
	Value      *axValue `json:"value"`
	Properties []struct {
		Name  string   `json:"name"`
		Value *axValue `json:"value"`
	} `json:"properties"`
	ChildIDs []string `json:"childIds"`
	Backend  int64    `json:"backendDOMNodeId"`
	FrameID  string   `json:"frameId"`
}

// SnapshotOptions shape a snapshot.
type SnapshotOptions struct {
	Ref         string // only this element's subtree
	Selector    string // only the subtree of the first element matching this CSS selector
	Interactive bool   // only interactive elements, headings and text inputs
	// Compact (experimental) renders a flatter, smaller view for agents: no
	// indentation, headings as Markdown, landmarks as section lines, merged
	// text, no images, and long runs of sibling links cut to a count. Element
	// refs are the same as in the full snapshot.
	Compact bool
	// Hrefs shows where links go (-> /path). Nil means the default: on,
	// except in interactive mode, which is meant to be small.
	Hrefs    *bool
	MaxChars int
	// Find returns only the lines matching this regular expression (or
	// plain text; case-insensitive), each under its landmark path with a
	// few lines of context. MaxChars bounds the answer.
	Find    string
	settled bool // already waited once for an empty page
}

// AXIssue is an accessibility problem found in the tree.
type AXIssue struct {
	Ref, Role, Problem string
}

var interactiveRoles = map[string]bool{
	"button": true, "link": true, "textbox": true, "searchbox": true, "combobox": true, "checkbox": true, "radio": true,
	"switch": true, "slider": true, "spinbutton": true, "tab": true, "menuitem": true, "menuitemcheckbox": true,
	"menuitemradio": true, "option": true, "listbox": true, "treeitem": true, "heading": true,
}

var structuralRoles = map[string]bool{
	"generic": true, "none": true, "presentation": true, "LayoutTable": true, "LayoutTableRow": true, "LayoutTableCell": true,
	"paragraph": false, "group": true, "Section": true, "div": true, "sectionheader": true, "sectionfooter": true,
}

var shownProps = []string{"level", "checked", "pressed", "selected", "expanded", "disabled", "required", "invalid", "focused", "readonly"}

type axTree struct {
	nodes map[string]*axNode
	root  *axNode
	order []*axNode // as the browser listed them (document order)
	seq   int64     // the out-of-process frame it was read from; 0 for the page
}

func (b *Browser) axTree(ctx context.Context, t *Tab, frame string) (*axTree, error) {
	return b.axTreeIn(ctx, t, t.session, 0, frame)
}

// axTreeIn reads a tree on a session: the tab's (seq 0) or an attached
// frame's, whose node IDs become frame-qualified refs.
func (b *Browser) axTreeIn(ctx context.Context, t *Tab, session string, seq int64, frame string) (*axTree, error) {
	var r struct {
		Nodes []*axNode `json:"nodes"`
	}
	params := map[string]any{}
	if frame != "" {
		params["frameId"] = frame
	}
	if err := b.callSession(ctx, t, session, "Accessibility.getFullAXTree", params, &r); err != nil {
		return nil, err
	}
	if len(r.Nodes) == 0 {
		return nil, errors.New("the page has no accessibility tree yet")
	}
	tree := &axTree{nodes: make(map[string]*axNode, len(r.Nodes)), root: r.Nodes[0], order: r.Nodes, seq: seq}
	for _, n := range r.Nodes {
		if n.Backend > backendMask {
			n.Backend = 0
		}
		n.Backend = qualify(seq, n.Backend)
		tree.nodes[n.NodeID] = n
	}
	return tree, nil
}

// Ref formats a backend node ID as an element ref: e42, or f2e42 for an
// element of an out-of-process frame (see oopif.go).
func Ref(backend int64) string {
	if seq, id := splitRef(backend); seq > 0 {
		return "f" + strconv.FormatInt(seq, 10) + "e" + strconv.FormatInt(id, 10)
	}
	return "e" + strconv.FormatInt(backend, 10)
}

// ParseRef turns an element ref back into a backend node ID.
// It accepts the forms agents copy out of a snapshot: e42, [ref=e42],
// ref=e42 and a bare 42, and frame refs such as f2e42.
func ParseRef(ref string) (int64, error) {
	s := strings.TrimSpace(ref)
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"))
	s = strings.Trim(strings.TrimPrefix(s, "ref="), "\"' ")
	bad := fmt.Errorf("invalid ref %q: refs look like e42 and come from snapshot; pass selector instead for CSS or text= selectors", ref)
	var seq int64
	if rest, ok := strings.CutPrefix(s, "f"); ok {
		fs, es, found := strings.Cut(rest, "e")
		n, err := strconv.ParseInt(fs, 10, 64)
		if !found || err != nil || n <= 0 || n > maxFrameSeq {
			return 0, bad
		}
		seq, s = n, "e"+es
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(s, "e"), 10, 64)
	if err != nil || n <= 0 || n > backendMask {
		return 0, bad
	}
	return qualify(seq, n), nil
}

type renderer struct {
	b           *Browser
	ctx         context.Context
	tab         *Tab
	sb          strings.Builder
	max         int
	truncated   bool
	interactive bool
	issues      []AXIssue
	frames      int
	compact     bool
	// text holds adjacent text in compact mode until an element line or a
	// block boundary flushes it; textRef is the nearest node with a ref.
	text    []string
	textRef int64
	// hrefs shows link targets; base is the page's URL, against which
	// same-origin links print as their path.
	hrefs bool
	base  *url.URL
	// keep records each line, with its depth and landmark path, for find;
	// path is the landmarks around the node being walked, and marks says
	// how much of each landmark the output holds (markShown and so on).
	keep      bool
	lines     []rline
	path      []string
	pathStr   string
	marks     map[int64]int
	lineBytes []byte
	// heads holds the ref of each landmark header line the compact view
	// wrote, in order (seen.go).
	heads []int64
	// lastName is the name of the element line the compact view wrote
	// last, until text follows it.
	lastName string
}

// rline is a snapshot line as find searches it.
type rline struct {
	text  string
	depth int
	path  string
}

// enter and leave track the landmark around the lines being written.
func (r *renderer) enter(n *axNode, role, name string) {
	r.path = append(r.path, markLabel(n, role, name))
	if r.keep {
		r.pathStr = strings.Join(r.path, " > ")
	}
	if r.marks != nil && !r.truncated {
		r.marks[n.Backend] = markPartly
	}
}

func (r *renderer) leave(n *axNode) {
	r.path = r.path[:len(r.path)-1]
	if r.keep {
		r.pathStr = strings.Join(r.path, " > ")
	}
	if r.marks != nil && !r.truncated {
		r.marks[n.Backend] = markShown
	}
}

// collapseWS equals strings.Join(strings.Fields(s), " ") with a zero-alloc
// fast path for single-spaced ASCII strings (the common case in AX trees).
func collapseWS(s string) string {
	if len(s) == 0 {
		return ""
	}
	if s[0] == ' ' || s[len(s)-1] == ' ' {
		return strings.Join(strings.Fields(s), " ")
	}
	prevSpace := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x80 || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f' {
			return strings.Join(strings.Fields(s), " ")
		}
		if c == ' ' {
			if prevSpace {
				return strings.Join(strings.Fields(s), " ")
			}
			prevSpace = true
		} else {
			prevSpace = false
		}
	}
	return s
}

func quote(s string, n int) string {
	s = collapseWS(s)
	if len(s) > n {
		s = s[:n] + "…"
	}
	return strconv.Quote(s)
}

const indentSpaces = "                                                                "

func writeIndent(sb *strings.Builder, depth int) {
	n := depth * 2
	for n > len(indentSpaces) {
		sb.WriteString(indentSpaces)
		n -= len(indentSpaces)
	}
	if n > 0 {
		sb.WriteString(indentSpaces[:n])
	}
}

func appendQuote(dst []byte, s string, n int) []byte {
	s = collapseWS(s)
	if len(s) > n {
		s = s[:n] + "…"
	}
	return strconv.AppendQuote(dst, s)
}

func appendRef(dst []byte, backend int64) []byte {
	if seq, id := splitRef(backend); seq > 0 {
		dst = append(dst, 'f')
		dst = strconv.AppendInt(dst, seq, 10)
		dst = append(dst, 'e')
		return strconv.AppendInt(dst, id, 10)
	}
	dst = append(dst, 'e')
	return strconv.AppendInt(dst, backend, 10)
}

func (r *renderer) line(depth int, s string) {
	if r.truncated {
		return
	}
	r.lastName = ""
	if r.max > 0 && r.sb.Len()+len(s) > r.max {
		r.truncated = true
		return
	}
	writeIndent(&r.sb, depth)
	r.sb.WriteString(s)
	r.sb.WriteByte('\n')
	if r.keep {
		r.lines = append(r.lines, rline{text: s, depth: depth, path: r.pathStr})
	}
}

func (r *renderer) lineFromBytes(depth int, b []byte) {
	if r.truncated {
		return
	}
	if r.max > 0 && r.sb.Len()+len(b) > r.max {
		r.truncated = true
		return
	}
	writeIndent(&r.sb, depth)
	r.sb.Write(b)
	r.sb.WriteByte('\n')
	if r.keep {
		r.lines = append(r.lines, rline{text: string(b), depth: depth, path: r.pathStr})
	}
}

func (r *renderer) walk(t *axTree, n *axNode, depth int, parentName string) {
	if n == nil || r.truncated {
		return
	}
	if r.compact {
		r.compactWalk(t, n, parentName, 0)
		return
	}
	role, name := n.Role.str(), strings.TrimSpace(n.Name.str())
	children := func(d int, pn string) {
		for _, id := range n.ChildIDs {
			r.walk(t, t.nodes[id], d, pn)
		}
	}
	if n.Ignored {
		children(depth, parentName)
		return
	}
	switch role {
	case "InlineTextBox", "LineBreak", "ListMarker":
		return
	case "StaticText":
		if name != "" && !r.interactive && !strings.Contains(parentName, name) {
			b := append(r.lineBytes[:0], "- text: "...)
			b = appendQuote(b, name, 300)
			r.lineBytes = b
			r.lineFromBytes(depth, b)
		}
		return
	case "RootWebArea", "WebArea":
		if n != t.root {
			children(depth, parentName)
			return
		}
	case "Iframe":
		r.iframe(t, n, depth)
		return
	}
	if structuralRoles[role] && name == "" {
		children(depth, parentName)
		return
	}
	if isLandmark(role, name) && n.Backend > 0 {
		r.enter(n, role, name)
		defer r.leave(n)
	}
	r.audit(n, role, name)
	if r.interactive && !interactiveRoles[role] {
		children(depth, parentName)
		return
	}
	b := append(r.lineBytes[:0], "- "...)
	b = append(b, role...)
	if name != "" {
		b = append(b, ' ')
		b = appendQuote(b, name, 160)
	}
	if len(n.Properties) > 0 {
		for _, want := range shownProps {
			for _, p := range n.Properties {
				if p.Name != want || p.Value == nil {
					continue
				}
				v := p.Value.str()
				switch v {
				case "false", "":
				case "true":
					b = append(b, " ["...)
					b = append(b, want...)
					b = append(b, ']')
				default:
					b = append(b, " ["...)
					b = append(b, want...)
					b = append(b, '=')
					b = append(b, v...)
					b = append(b, ']')
				}
			}
		}
	}
	if n.Backend > 0 {
		b = append(b, " [ref="...)
		b = appendRef(b, n.Backend)
		b = append(b, ']')
	}
	if v := n.Value.str(); v != "" && role != "link" {
		b = append(b, ": "...)
		b = appendQuote(b, v, 200)
	} else if u := linkURL(n, role); u != "" && r.hrefs {
		b = append(b, " -> "...)
		b = append(b, href(u, r.base)...)
	}
	r.lineBytes = b
	r.lineFromBytes(depth, b)
	children(depth+1, name)
}

// audit records the basic accessibility issues the tree shows directly.
func (r *renderer) audit(n *axNode, role, name string) {
	if name != "" || n.Backend == 0 {
		return
	}
	var problem string
	switch role {
	case "button", "link", "menuitem", "tab":
		problem = "has no accessible name"
	case "textbox", "searchbox", "combobox", "checkbox", "radio", "switch", "slider", "spinbutton", "listbox":
		problem = "form control has no label"
	case "img", "image":
		problem = "image has no alt text"
	default:
		return
	}
	r.issues = append(r.issues, AXIssue{Ref: Ref(n.Backend), Role: role, Problem: problem})
}

// iframe inlines a frame's tree: a same-process frame's, or, with frames
// on, an out-of-process frame's from its own session. Other cross-origin
// frames are listed without content.
func (r *renderer) iframe(t *axTree, n *axNode, depth int) {
	r.line(depth, "- iframe [ref="+Ref(n.Backend)+"]")
	r.frames++
	if r.frames > 10 || n.Backend == 0 {
		return
	}
	var d struct {
		Node struct {
			FrameID string `json:"frameId"`
		} `json:"node"`
	}
	if err := r.b.call(r.ctx, r.tab, "DOM.describeNode", map[string]any{"backendNodeId": n.Backend}, &d); err != nil || d.Node.FrameID == "" {
		return
	}
	sub, err := r.b.subTree(r.ctx, r.tab, t, d.Node.FrameID)
	if err != nil {
		r.line(depth+1, "- (cross-origin frame: content not inspected)")
		return
	}
	// The frame's elements get refs like the page's, so remember them too:
	// otherwise a ref here whose id an earlier page used reads as stale.
	r.b.remember(r.tab, treeRefs(sub))
	for _, id := range sub.root.ChildIDs {
		r.walk(sub, sub.nodes[id], depth+1, "")
	}
}

// Snapshot renders the active tab's accessibility tree as compact lines with
// element refs, for example: - button "Sign up" [ref=e42].
func (b *Browser) Snapshot(ctx context.Context, tabID string, o SnapshotOptions) (string, []AXIssue, error) {
	t, err := b.acquire(ctx, tabID)
	if err != nil {
		return "", nil, err
	}
	defer b.release(t)
	return b.snapshot(ctx, t, o)
}

func (b *Browser) snapshot(ctx context.Context, t *Tab, o SnapshotOptions) (string, []AXIssue, error) {
	tree, err := b.axTree(ctx, t, "")
	if err != nil {
		return "", nil, err
	}
	b.remember(t, treeRefs(tree))
	b.keep(t, tree)
	base := func() *url.URL {
		b.mu.Lock()
		defer b.mu.Unlock()
		u, _ := url.Parse(t.URL)
		return u
	}()
	start := tree.root
	if o.Ref != "" || o.Selector != "" {
		id, err := b.node(ctx, t, Target{Ref: o.Ref, Selector: o.Selector})
		if err != nil {
			// A selector passed as ref scopes the snapshot the same way.
			sid, serr := b.node(ctx, t, Target{Selector: o.Ref})
			if serr != nil {
				return "", nil, err
			}
			id = sid
		}
		if seq, _ := splitRef(id); seq != 0 {
			// An element of an out-of-process frame: its tree is the frame's.
			ft, ferr := b.refTree(ctx, t, id)
			if ferr != nil {
				return "", nil, ferr
			}
			b.remember(t, treeRefs(ft))
			tree = ft
		}
		start = nil
		for _, n := range tree.nodes {
			if n.Backend == id {
				start = n
				break
			}
		}
		if start == nil {
			// The page re-rendered: find the element again by role and name.
			if nid, _, rerr := b.relocate(ctx, t, Ref(id)); rerr == nil {
				for _, n := range tree.order {
					if n.Backend == nid {
						start = n
						break
					}
				}
			}
		}
		if start == nil {
			if o.Ref == "" {
				return "", nil, fmt.Errorf("the element matching %s is not in the accessibility tree; take a full snapshot", jsString(o.Selector))
			}
			return "", nil, fmt.Errorf("ref %s is not in the current page; take a new snapshot", o.Ref)
		}
	}
	// render walks the tree in at most max bytes (0: all of it); keep also
	// records each line for find.
	render := func(size int, keep bool) *renderer {
		r := &renderer{b: b, ctx: ctx, tab: t, max: size, interactive: o.Interactive, compact: o.Compact, hrefs: !o.Interactive, base: base, keep: keep, marks: map[int64]int{}}
		est := min(len(tree.order)*48, 64<<10)
		if size > 0 && size < est {
			est = size
		}
		if est > 0 {
			r.sb.Grow(est)
		}
		if o.Hrefs != nil {
			r.hrefs = *o.Hrefs
		}
		if start != tree.root {
			r.walk(tree, start, 0, "")
		} else {
			for _, id := range start.ChildIDs {
				r.walk(tree, tree.nodes[id], 0, "")
			}
		}
		r.flush()
		return r
	}
	find := o.Find != ""
	limit := o.MaxChars
	if find {
		limit = 0
	}
	r := render(limit, find)
	if r.sb.Len() == 0 && o.Ref == "" && !o.settled {
		// A page between documents or still rendering: wait for it once.
		var state string
		if b.eval(ctx, t, "document.readyState", &state) == nil && state != "complete" {
			_, _ = b.waitLoad(ctx, t, 10*time.Second)
		} else {
			time.Sleep(time.Second)
		}
		o.settled = true
		return b.snapshot(ctx, t, o)
	}
	b.mu.Lock()
	head := fmt.Sprintf("Tab %s: %s\nURL: %s\n", t.ID, quote(t.Title, 200), t.URL)
	if t.dialog != nil {
		head += fmt.Sprintf("Open %s dialog: %s (answer it with handle_dialog)\n", t.dialog.Type, quote(t.dialog.Message, 300))
	}
	b.mu.Unlock()
	switch {
	case find:
		budget := o.MaxChars - len(head)
		if o.MaxChars <= 0 {
			budget = 1 << 30
		}
		return head + findLines(r.lines, o.Find, budget), r.issues, nil
	case r.truncated:
		return head + overBudget(tree, start, o.MaxChars-len(head), render), r.issues, nil
	case r.sb.Len() == 0:
		return head + "(the page has no visible content yet)\n", r.issues, nil
	}
	if o.Compact {
		// A part read on its own is shown whole; the whole page says which
		// landmarks are the same as an earlier view showed them.
		return head + b.seenBefore(t, r.sb.String(), r.heads, start == tree.root), r.issues, nil
	}
	return head + r.sb.String(), r.issues, nil
}

// overBudget is a snapshot of a page longer than its budget: an outline of
// every landmark (with ref, element count and whether it is shown), then as
// much of the page as fits, then how to read the rest.
func overBudget(tree *axTree, start *axNode, budget int, render func(size int, keep bool) *renderer) string {
	entries, total := outline(tree, start)
	intro := fmt.Sprintf("This page is longer than maxChars; it has %s. Outline (snapshot ref=<ref> reads one part whole, find=<text> searches the whole page):\n", elements(total))
	if len(entries) == 0 {
		intro = fmt.Sprintf("This page is longer than maxChars; it has %s and no landmarks (find=<text> searches the whole page, snapshot ref=<ref> reads one part).\n", elements(total))
	}
	foot := "… (cut at maxChars: the outline above lists every part; read one with snapshot ref=<ref>, or search with find=<text>)\n"
	// The outline is kept to half the budget; with every landmark marked
	// "(partly shown)", the longest mark, it sizes the room left for content.
	most := map[int64]int{}
	for _, e := range entries {
		most[e.ref] = markPartly
	}
	half := max(budget/2, 600)
	room := budget - len(intro) - len(outlineText(entries, most, half)) - len("---\n") - len(foot)
	shown := map[int64]int{}
	content := ""
	if room > 0 {
		r := render(room, false)
		content, shown = r.sb.String(), r.marks
	}
	return intro + outlineText(entries, shown, half) + "---\n" + content + foot
}

// unsearched is what find leaves out of a line: refs and link targets.
var unsearched = regexp.MustCompile(` \[ref=(?:f\d+)?e\d+\]|^\[(?:f\d+)?e\d+\] | -> \S+$`)

// findContext is how many lines find shows after a match (deeper or level
// with it), like grep -A.
const findContext = 6

// stripUnsearched removes the same spans as unsearched (` [ref=eN]`, leading
// `[eN] `, and trailing ` -> \S+`) without invoking the regex engine on lines
// that hold none of them.
func stripUnsearched(s string) string {
	// Leading "[eN] "
	// Leading "[eN] " or "[fMeN] "
	if len(s) > 4 && s[0] == '[' && (s[1] == 'e' || s[1] == 'f') {
		i := 1
		if s[i] == 'f' {
			i++
			fStart := i
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			if i == fStart || i >= len(s) || s[i] != 'e' {
				i = 0
			}
		}
		if i > 0 && i < len(s) && s[i] == 'e' {
			i++
			eStart := i
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			if i > eStart && i+1 < len(s) && s[i] == ']' && s[i+1] == ' ' {
				s = s[i+2:]
			}
		}
	}
	// Trailing " -> \S+"
	if j := strings.LastIndex(s, " -> "); j >= 0 {
		tail := s[j+4:]
		if len(tail) > 0 && !strings.ContainsAny(tail, " \t\n\r\v\f") {
			s = s[:j]
		}
	}
	// Inline " [ref=eN]" or " [ref=fMeN]"
	if !strings.Contains(s, " [ref=") {
		return s
	}
	return unsearched.ReplaceAllString(s, "")
}

// findLines is a snapshot of the lines matching pattern (a regular
// expression or, if it is not one, plain text; case-insensitive), each
// block under its landmark path, with its parent line before it and a few
// lines after. Over budget it keeps the first match of every landmark
// before more matches of any one, and says where the others are.
func findLines(lines []rline, pattern string, budget int) string {
	re, err := regexp.Compile("(?i)" + pattern)
	if err != nil {
		re = regexp.MustCompile("(?i)" + regexp.QuoteMeta(pattern))
	}
	type block struct {
		from, to, matches int
		path              string
		rendered          string
	}
	var blocks []*block
	total := 0
	for i, l := range lines {
		if !re.MatchString(stripUnsearched(l.text)) {
			continue
		}
		total++
		from, end := i, i
		if i > 0 && lines[i-1].depth < l.depth {
			from = i - 1
		}
		for j := i + 1; j < len(lines) && j <= i+findContext && lines[j].depth >= l.depth; j++ {
			end = j
		}
		if n := len(blocks); n > 0 && from <= blocks[n-1].to+1 && blocks[n-1].path == l.path {
			blocks[n-1].to = max(blocks[n-1].to, end)
			blocks[n-1].matches++
			continue
		}
		blocks = append(blocks, &block{from: from, to: end, matches: 1, path: l.path})
	}
	quoted := strconv.Quote(pattern)
	if total == 0 {
		return "no matches for " + quoted + " (find searches the names, values and text of every element on the page)\n"
	}
	text := func(bl *block) string {
		if bl.rendered != "" {
			return bl.rendered
		}
		var sb strings.Builder
		where := bl.path
		if where == "" {
			where = "outside landmarks"
		}
		sb.WriteString("in ")
		sb.WriteString(where)
		sb.WriteString(":\n")
		base := lines[bl.from].depth
		for _, l := range lines[bl.from : bl.to+1] {
			base = min(base, l.depth)
		}
		for _, l := range lines[bl.from : bl.to+1] {
			writeIndent(&sb, l.depth-base)
			sb.WriteString(l.text)
			sb.WriteByte('\n')
		}
		bl.rendered = sb.String()
		return bl.rendered
	}
	// The first block of every landmark, then the rest, in page order.
	order := make([]*block, 0, len(blocks))
	firsts := make(map[string]bool, 8)
	inOrder := make(map[*block]bool, len(blocks))
	for _, bl := range blocks {
		if !firsts[bl.path] {
			firsts[bl.path] = true
			order = append(order, bl)
			inOrder[bl] = true
		}
	}
	for _, bl := range blocks {
		if len(order) == len(blocks) {
			break
		}
		if !inOrder[bl] {
			order = append(order, bl)
		}
	}
	head := fmt.Sprintf("%d matches for %s:\n", total, quoted)
	if total == 1 {
		head = "1 match for " + quoted + ":\n"
	}
	used := len(head) + 200
	picked := map[*block]bool{}
	for _, bl := range order {
		if n := len(text(bl)); used+n <= budget || len(picked) == 0 {
			used += n
			picked[bl] = true
		}
	}
	var sb strings.Builder
	sb.WriteString(head)
	left := map[string]int{}
	var leftOrder []string
	for _, bl := range blocks {
		if picked[bl] {
			sb.WriteString(text(bl))
			continue
		}
		if left[bl.path] == 0 {
			leftOrder = append(leftOrder, bl.path)
		}
		left[bl.path] += bl.matches
	}
	if len(leftOrder) > 0 {
		var parts []string
		for _, p := range leftOrder {
			where := p
			if where == "" {
				where = "outside landmarks"
			}
			parts = append(parts, fmt.Sprintf("%d in %s", left[p], where))
		}
		sb.WriteString("… more matches not shown: " + clipRunes(strings.Join(parts, "; "), 600) + ". Narrow find, or snapshot ref=<ref> to read one part.\n")
	}
	return sb.String()
}

// landmarks start a section line in the compact view.
var landmarks = map[string]bool{"banner": true, "navigation": true, "main": true, "contentinfo": true, "complementary": true,
	"search": true, "form": true, "dialog": true, "alertdialog": true, "region": true}

// compactLinkRun is how many sibling links the compact view lists before it
// cuts the rest to a count.
const compactLinkRun = 8

// blockRoles end a run of text in the compact view, so each paragraph, list
// item, cell and so on is its own line.
var blockRoles = map[string]bool{"paragraph": true, "listitem": true, "cell": true, "gridcell": true, "columnheader": true,
	"rowheader": true, "row": true, "article": true, "section": true, "blockquote": true, "figure": true, "caption": true,
	"term": true, "definition": true, "list": true, "table": true, "group": true, "note": true, "status": true, "alert": true}

// flush writes the pending text as one quoted line, so page text can never
// read as an element, heading or section line. Text is never cut except by
// MaxChars, and then the cut says which ref shows the rest.
func (r *renderer) flush() {
	if len(r.text) == 0 {
		return
	}
	s := strings.Join(strings.Fields(strings.Join(r.text, " ")), " ")
	r.text = r.text[:0]
	q := strconv.Quote(s)
	if r.truncated || r.max <= 0 || r.sb.Len()+len(q) <= r.max {
		r.line(0, q)
		return
	}
	note := " … (text cut: snapshot with ref=" + Ref(r.textRef) + " shows the rest)"
	if r.textRef == 0 {
		note = " … (text cut)"
	}
	room := r.max - r.sb.Len() - len(note) - 1
	for n := len(s); room > 40 && n > 0; {
		n = min(n, room)
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		if q = strconv.Quote(s[:n]); len(q) <= room {
			r.sb.WriteString(q + note + "\n")
			break
		}
		n -= len(q) - room
	}
	r.truncated = true
}

// quoteless collapses whitespace and cuts s at n bytes on a rune boundary.
func quoteless(s string, n int) string {
	s = collapseWS(s)
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

func (r *renderer) compactWalk(t *axTree, n *axNode, parentName string, nearest int64) {
	if n == nil || r.truncated {
		return
	}
	role, name := n.Role.str(), strings.TrimSpace(n.Name.str())
	if n.Backend > 0 {
		nearest = n.Backend
	}
	linkish := func(c *axNode) bool {
		return c != nil && !c.Ignored && (c.Role.str() == "link" || c.Role.str() == "listitem" && onlyLink(t, c))
	}
	children := func(pn string) {
		links := 0
		for i, id := range n.ChildIDs {
			c := t.nodes[id]
			if linkish(c) {
				links++
				if links > compactLinkRun {
					rest := 0
					for _, id := range n.ChildIDs[i:] {
						if linkish(t.nodes[id]) {
							rest++
						}
					}
					r.flush()
					where := ""
					if nearest > 0 {
						where = " (snapshot ref=" + Ref(nearest) + " lists them)"
					}
					r.line(0, fmt.Sprintf("… %d more links%s", rest, where))
					return
				}
			} else if c == nil || c.Role.str() != "StaticText" || !separator(c.Name.str()) {
				links = 0
			}
			r.compactWalk(t, c, pn, nearest)
		}
	}
	if n.Ignored {
		children(parentName)
		return
	}
	switch role {
	case "InlineTextBox", "LineBreak", "ListMarker", "img", "image", "graphics-document", "graphics-symbol", "svg":
		return
	case "StaticText":
		if name != "" && !strings.Contains(parentName, name) && !separator(name) {
			if len(r.text) == 0 {
				if sameLabel(name, r.lastName) {
					// The label of the control just written ("[e5] checkbox
					// I agree" then "I agree"): its name says it already.
					r.lastName = ""
					return
				}
				r.textRef = nearest
			}
			r.text = append(r.text, name)
		}
		return
	case "RootWebArea", "WebArea":
		if n != t.root {
			children(parentName)
			return
		}
	case "Iframe":
		r.flush()
		r.line(0, "["+Ref(n.Backend)+"] iframe")
		return
	case "heading":
		r.flush()
		level := 2
		for _, p := range n.Properties {
			if p.Name == "level" && p.Value != nil {
				if l, err := strconv.Atoi(p.Value.str()); err == nil && l >= 1 && l <= 6 {
					level = l
				}
			}
		}
		r.line(0, strings.Repeat("#", level)+" "+quoteless(name, 160))
		return
	}
	if landmarks[role] && (role != "region" || name != "") {
		r.flush()
		label := role
		if name != "" {
			label += " " + quoteless(name, 80)
		}
		if n.Backend > 0 {
			r.enter(n, role, name)
			defer r.leave(n)
		}
		r.line(0, "== "+label+" ==")
		if !r.truncated {
			r.heads = append(r.heads, n.Backend)
		}
		children(name)
		r.flush()
		return
	}
	if !interactiveRoles[role] || n.Backend == 0 {
		if blockRoles[role] {
			r.flush()
			children(parentName)
			r.flush()
			return
		}
		children(parentName)
		return
	}
	if len(r.text) > 0 && sameLabel(strings.Join(r.text, " "), name) {
		// The control's label as text right before it ("Email" then
		// "[e5] textbox Email"): its name says it already.
		r.text = r.text[:0]
	}
	r.flush()
	r.lastName = name
	b := append(r.lineBytes[:0], '[')
	b = appendRef(b, n.Backend)
	b = append(b, "] "...)
	b = append(b, role...)
	if name != "" {
		b = append(b, ' ')
		b = append(b, quoteless(name, 100)...)
	}
	if len(n.Properties) > 0 {
		for _, want := range shownProps {
			if want == "level" || want == "focused" {
				continue
			}
			for _, p := range n.Properties {
				if p.Name == want && p.Value != nil && p.Value.str() == "true" {
					b = append(b, " ("...)
					b = append(b, want...)
					b = append(b, ')')
				}
			}
		}
	}
	if v := n.Value.str(); v != "" && role != "link" {
		b = append(b, " = "...)
		b = strconv.AppendQuote(b, quoteless(v, 120))
	} else if u := linkURL(n, role); u != "" && r.hrefs {
		b = append(b, " -> "...)
		b = append(b, href(u, r.base)...)
	}
	opts, native := nativeOptions(t, n, role)
	if native {
		// A <select>: select_option takes an option's label, so the
		// options are listed on its line, without refs of their own.
		b = append(b, " options: "...)
		b = append(b, opts...)
	}
	r.lineBytes = b
	r.lineFromBytes(0, b)
	if (role == "listbox" || role == "combobox") && !native {
		children(name)
		r.flush()
	}
}

// selectOptionsMax is the most options a <select>'s line lists.
const selectOptionsMax = 30

// nativeOptions lists the options of a native <select> (a combobox holding
// a MenuListPopup of options) for the compact view: "A | B | C", the
// selected one shown by the combobox's value. ok is false for any other
// element, whose options keep their own lines and refs.
func nativeOptions(t *axTree, n *axNode, role string) (string, bool) {
	if role != "combobox" || len(n.ChildIDs) != 1 {
		return "", false
	}
	popup := t.nodes[n.ChildIDs[0]]
	if popup == nil || popup.Role.str() != "MenuListPopup" {
		return "", false
	}
	var names []string
	more := 0
	// A <select> inside its <label> has an ignored node between the popup
	// and its options: look through ignored nodes.
	var walk func(ids []string) bool
	walk = func(ids []string) bool {
		for _, id := range ids {
			c := t.nodes[id]
			if c == nil {
				continue
			}
			if c.Ignored {
				if !walk(c.ChildIDs) {
					return false
				}
				continue
			}
			if c.Role.str() != "option" {
				return false
			}
			if len(names) == selectOptionsMax {
				more++
				continue
			}
			names = append(names, quoteless(strings.TrimSpace(c.Name.str()), 60))
		}
		return true
	}
	if !walk(popup.ChildIDs) || len(names) == 0 {
		return "", false
	}
	out := strings.Join(names, " | ")
	if more > 0 {
		out += fmt.Sprintf(" | … %d more (select_option takes any option's label)", more)
	}
	return out, true
}

// onlyLink reports whether a list item holds a single link and nothing else
// worth showing, as in navigation menus.
func onlyLink(t *axTree, n *axNode) bool {
	links := 0
	var visit func(n *axNode) bool
	visit = func(n *axNode) bool {
		for _, id := range n.ChildIDs {
			c := t.nodes[id]
			if c == nil {
				continue
			}
			switch c.Role.str() {
			case "link":
				links++
			case "StaticText", "InlineTextBox", "ListMarker", "generic", "none", "img", "image":
				if !visit(c) {
					return false
				}
			default:
				if interactiveRoles[c.Role.str()] {
					return false
				}
				if !visit(c) {
					return false
				}
			}
		}
		return true
	}
	return visit(n) && links == 1
}

// separator reports whether page text is only punctuation that separates
// links or items ("·", "|", "/"), which the compact view leaves out.
func separator(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return true
	}
	for _, c := range s {
		if !strings.ContainsRune("·•|/\\-–—,;:>»›‹«<*~ \u00a0", c) {
			return false
		}
	}
	return true
}

// sameLabel reports whether text says what a control's name says, as a
// visible label does ("Email:" for a textbox named "Email").
func sameLabel(text, name string) bool {
	norm := func(s string) string {
		return strings.ToLower(strings.TrimRight(collapseWS(s), " :*"))
	}
	t := norm(text)
	return t != "" && t == norm(name)
}
