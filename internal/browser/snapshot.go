// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type axValue struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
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
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func (v *axValue) str() string {
	if v == nil || len(v.Value) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(v.Value, &s) == nil {
		return s
	}
	return string(v.Value)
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
	settled  bool // already waited once for an empty page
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
}

func (b *Browser) axTree(ctx context.Context, t *Tab, frame string) (*axTree, error) {
	var r struct {
		Nodes []*axNode `json:"nodes"`
	}
	params := map[string]any{}
	if frame != "" {
		params["frameId"] = frame
	}
	if err := b.call(ctx, t, "Accessibility.getFullAXTree", params, &r); err != nil {
		return nil, err
	}
	if len(r.Nodes) == 0 {
		return nil, errors.New("the page has no accessibility tree yet")
	}
	tree := &axTree{nodes: make(map[string]*axNode, len(r.Nodes)), root: r.Nodes[0], order: r.Nodes}
	for _, n := range r.Nodes {
		tree.nodes[n.NodeID] = n
	}
	return tree, nil
}

// Ref formats a backend node ID as an element ref.
func Ref(backend int64) string { return "e" + strconv.FormatInt(backend, 10) }

// ParseRef turns an element ref back into a backend node ID.
// It accepts the forms agents copy out of a snapshot: e42, [ref=e42],
// ref=e42 and a bare 42.
func ParseRef(ref string) (int64, error) {
	s := strings.TrimSpace(ref)
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"))
	s = strings.Trim(strings.TrimPrefix(s, "ref="), "\"' ")
	n, err := strconv.ParseInt(strings.TrimPrefix(s, "e"), 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid ref %q: refs look like e42 and come from snapshot; pass selector instead for CSS or text= selectors", ref)
	}
	return n, nil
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
}

func quote(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "…"
	}
	return strconv.Quote(s)
}

func (r *renderer) line(depth int, s string) {
	if r.truncated {
		return
	}
	if r.max > 0 && r.sb.Len()+len(s) > r.max {
		r.truncated = true
		return
	}
	r.sb.WriteString(strings.Repeat("  ", depth))
	r.sb.WriteString(s)
	r.sb.WriteByte('\n')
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
			r.line(depth, "- text: "+quote(name, 300))
		}
		return
	case "RootWebArea", "WebArea":
		if n != t.root {
			children(depth, parentName)
			return
		}
	case "Iframe":
		r.iframe(n, depth)
		return
	}
	if structuralRoles[role] && name == "" {
		children(depth, parentName)
		return
	}
	r.audit(n, role, name)
	if r.interactive && !interactiveRoles[role] {
		children(depth, parentName)
		return
	}
	var sb strings.Builder
	sb.WriteString("- ")
	sb.WriteString(role)
	if name != "" {
		sb.WriteString(" " + quote(name, 160))
	}
	for _, want := range shownProps {
		for _, p := range n.Properties {
			if p.Name != want || p.Value == nil {
				continue
			}
			v := p.Value.str()
			switch v {
			case "false", "":
			case "true":
				sb.WriteString(" [" + want + "]")
			default:
				sb.WriteString(" [" + want + "=" + v + "]")
			}
		}
	}
	if n.Backend > 0 {
		sb.WriteString(" [ref=" + Ref(n.Backend) + "]")
	}
	if v := n.Value.str(); v != "" && role != "link" {
		sb.WriteString(": " + quote(v, 200))
	} else if u := linkURL(n, role); u != "" && r.hrefs {
		sb.WriteString(" -> " + href(u, r.base))
	}
	r.line(depth, sb.String())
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

// iframe inlines a same-process frame's tree; cross-origin frames run in
// their own process and are listed without content.
func (r *renderer) iframe(n *axNode, depth int) {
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
	sub, err := r.b.axTree(r.ctx, r.tab, d.Node.FrameID)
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
	r := &renderer{b: b, ctx: ctx, tab: t, max: o.MaxChars, interactive: o.Interactive, compact: o.Compact, hrefs: !o.Interactive}
	if o.Hrefs != nil {
		r.hrefs = *o.Hrefs
	}
	b.mu.Lock()
	r.base, _ = url.Parse(t.URL)
	b.mu.Unlock()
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
		r.walk(tree, start, 0, "")
	} else {
		for _, id := range start.ChildIDs {
			r.walk(tree, tree.nodes[id], 0, "")
		}
	}
	r.flush()
	b.mu.Lock()
	head := fmt.Sprintf("Tab %s: %s\nURL: %s\n", t.ID, quote(t.Title, 200), t.URL)
	if t.dialog != nil {
		head += fmt.Sprintf("Open %s dialog: %s (answer it with handle_dialog)\n", t.dialog.Type, quote(t.dialog.Message, 300))
	}
	b.mu.Unlock()
	out := head + r.sb.String()
	if r.truncated {
		out += "… (truncated at " + strconv.Itoa(o.MaxChars) + " characters: pass ref to snapshot one part, or interactive=true)\n"
	}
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
	if r.sb.Len() == 0 {
		out += "(the page has no visible content yet)\n"
	}
	return out, r.issues, nil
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
	note := " … (text cut: snapshot with ref=" + Ref(r.textRef) + " and a larger maxChars shows the rest)"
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
	s = strings.Join(strings.Fields(s), " ")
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
			} else {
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
		if name != "" && !strings.Contains(parentName, name) {
			if len(r.text) == 0 {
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
		r.line(0, "== "+label+" ==")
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
	r.flush()
	var sb strings.Builder
	sb.WriteString("[" + Ref(n.Backend) + "] " + role)
	if name != "" {
		sb.WriteString(" " + quoteless(name, 100))
	}
	for _, want := range shownProps {
		if want == "level" || want == "focused" {
			continue
		}
		for _, p := range n.Properties {
			if p.Name == want && p.Value != nil && p.Value.str() == "true" {
				sb.WriteString(" (" + want + ")")
			}
		}
	}
	if v := n.Value.str(); v != "" && role != "link" {
		sb.WriteString(" = " + strconv.Quote(quoteless(v, 120)))
	} else if u := linkURL(n, role); u != "" && r.hrefs {
		sb.WriteString(" -> " + href(u, r.base))
	}
	r.line(0, sb.String())
	if role == "listbox" || role == "combobox" {
		children(name)
		r.flush()
	}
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
