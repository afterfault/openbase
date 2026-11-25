package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type axValue struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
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
	Interactive bool   // only interactive elements, headings and text inputs
	MaxChars    int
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
	tree := &axTree{nodes: make(map[string]*axNode, len(r.Nodes)), root: r.Nodes[0]}
	for _, n := range r.Nodes {
		tree.nodes[n.NodeID] = n
	}
	return tree, nil
}

// Ref formats a backend node ID as an element ref.
func Ref(backend int64) string { return "e" + strconv.FormatInt(backend, 10) }

// ParseRef turns an element ref back into a backend node ID.
func ParseRef(ref string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimPrefix(ref, "e"), 10, 64)
	if err != nil || n <= 0 || !strings.HasPrefix(ref, "e") {
		return 0, fmt.Errorf("invalid ref %q: refs look like e42 and come from snapshot", ref)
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
	for _, id := range sub.root.ChildIDs {
		r.walk(sub, sub.nodes[id], depth+1, "")
	}
}

// Snapshot renders the active tab's accessibility tree as compact lines with
// element refs, for example: - button "Sign up" [ref=e42].
func (b *Browser) Snapshot(ctx context.Context, tabID string, o SnapshotOptions) (string, []AXIssue, error) {
	t, err := b.tab(tabID)
	if err != nil {
		return "", nil, err
	}
	tree, err := b.axTree(ctx, t, "")
	if err != nil {
		return "", nil, err
	}
	r := &renderer{b: b, ctx: ctx, tab: t, max: o.MaxChars, interactive: o.Interactive}
	start := tree.root
	if o.Ref != "" {
		id, err := ParseRef(o.Ref)
		if err != nil {
			return "", nil, err
		}
		start = nil
		for _, n := range tree.nodes {
			if n.Backend == id {
				start = n
				break
			}
		}
		if start == nil {
			return "", nil, fmt.Errorf("ref %s is not in the current page; take a new snapshot", o.Ref)
		}
		r.walk(tree, start, 0, "")
	} else {
		for _, id := range start.ChildIDs {
			r.walk(tree, tree.nodes[id], 0, "")
		}
	}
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
	if r.sb.Len() == 0 {
		out += "(the page has no visible content yet)\n"
	}
	return out, r.issues, nil
}
