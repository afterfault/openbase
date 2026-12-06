// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Element is how an element an agent acted on can be found again without
// its ref, for compiling a run into a function: its accessible role and
// name, the attributes durable locators use, and how many elements each
// candidate locator matched on the page at that moment.
type Element struct {
	Role        string      `json:"role,omitempty"`
	Name        string      `json:"name,omitempty"`
	Tag         string      `json:"tag,omitempty"`
	Type        string      `json:"type,omitempty"`
	ID          string      `json:"id,omitempty"`
	NameAttr    string      `json:"nameAttr,omitempty"`
	TestID      string      `json:"testId,omitempty"`
	Placeholder string      `json:"placeholder,omitempty"`
	Label       string      `json:"label,omitempty"`
	Text        string      `json:"text,omitempty"`
	Candidates  []Candidate `json:"candidates,omitempty"`
}

// Candidate is one locator for an element: Count is how many elements it
// matched, Index where the element was among them (-1: not matched).
type Candidate struct {
	Kind     string `json:"kind"`
	Selector string `json:"selector"`
	Count    int    `json:"count"`
	Index    int    `json:"index"`
}

// elementJS reads what durable locators are built from. The role and name
// follow the selector engine's role= rules, so a role locator built from
// them finds the element with the same engine.
const elementJS = `function() {
  const e = this, norm = s => (s || "").replace(/\s+/g, " ").trim();
  const attr = n => e.getAttribute(n) || "";
  let role = attr("role").trim().split(/\s+/)[0].toLowerCase();
  const tag = e.tagName.toLowerCase(), type = (attr("type") || "").toLowerCase();
  if (!role) {
    if (tag === "a" && e.hasAttribute("href")) role = "link";
    else if (tag === "button" || (tag === "input" && ["button", "submit", "reset", "image"].includes(type))) role = "button";
    else if (tag === "input" && type === "checkbox") role = "checkbox";
    else if (tag === "input" && type === "radio") role = "radio";
    else if (tag === "input" && type === "search") role = "searchbox";
    else if (tag === "input" && ["range"].includes(type)) role = "slider";
    else if (tag === "input" && ["number"].includes(type)) role = "spinbutton";
    else if (tag === "input" && !["hidden", "file", "color", "date", "datetime-local", "month", "time", "week"].includes(type)) role = "textbox";
    else if (tag === "textarea") role = "textbox";
    else if (tag === "select") role = (e.multiple || e.size > 1) ? "listbox" : "combobox";
    else if (/^h[1-6]$/.test(tag)) role = "heading";
  }
  let label = "";
  if (e.labels && e.labels.length) label = norm([...e.labels].map(l => l.textContent).join(" "));
  let name = "";
  const by = attr("aria-labelledby");
  if (by) name = by.split(/\s+/).map(id => { const l = e.getRootNode().getElementById(id); return l ? norm(l.textContent) : ""; }).join(" ").trim();
  if (!name) name = norm(attr("aria-label"));
  if (!name) name = label;
  if (!name && tag === "img") name = norm(e.alt);
  if (!name && tag === "input") {
    if (["button", "submit", "reset"].includes(type)) name = norm(e.value) || (type === "submit" ? "Submit" : "");
    else if (type === "image") name = norm(e.alt);
    else name = norm(attr("placeholder")) || norm(e.title);
  }
  if (!name && (tag === "textarea" || tag === "select")) name = norm(attr("placeholder")) || norm(e.title);
  const text = ["input", "textarea", "select"].includes(tag) ? "" : norm(e.innerText || e.textContent);
  // Only some roles take their name from their content (ARIA); a landmark
  // or a list named by all its text would not be found again.
  const fromContent = ["button", "cell", "checkbox", "columnheader", "gridcell", "heading", "link", "menuitem", "menuitemcheckbox",
    "menuitemradio", "option", "radio", "row", "rowheader", "switch", "tab", "tooltip", "treeitem"];
  if (!name) name = (!role || fromContent.includes(role) ? text : "") || norm(e.title);
  return {role, name: name.slice(0, 200), tag, type, id: e.id || "", nameAttr: attr("name"),
    testId: attr("data-testid") || attr("data-test-id") || attr("data-test") || attr("data-qa") || "",
    placeholder: norm(attr("placeholder")), label: label.slice(0, 200), text: text.slice(0, 200)};
}`

// Describe reports how the target can be found again without its ref (see
// Element). It reads the page only and waits for the element no longer
// than the target's wait.
func (b *Browser) Describe(ctx context.Context, tabID string, t Target) (Element, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return Element{}, err
	}
	id, err := b.node(ctx, tab, t)
	if err != nil {
		return Element{}, err
	}
	if t.Ref != "" {
		// A ref to an element the page has since replaced (a re-render):
		// the action finds its replacement by role and name (retry), so
		// the description is of that one too, under the same rule.
		var connected bool
		if err := b.callOn(ctx, tab, id, "function() { return this.isConnected; }", nil, &connected); err == nil && !connected {
			// Bounded, so a large page still leaves time to describe the
			// old element (its role and name hold) if this fails.
			rctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			if next, _, err := b.relocate(rctx, tab, t.Ref); err == nil {
				id = next
			}
			cancel()
		}
	}
	var e Element
	if err := b.callOn(ctx, tab, id, elementJS, nil, &e); err != nil {
		return Element{}, err
	}
	b.mu.Lock()
	if m, ok := tab.refs[id]; ok && m.role != "" && e.Role == "" {
		e.Role = m.role
	}
	b.mu.Unlock()
	if t.Selector != "" {
		e.Candidates = append(e.Candidates, Candidate{Kind: "given", Selector: t.Selector})
	}
	e.Candidates = append(e.Candidates, ElementCandidates(e)...)
	if len(e.Candidates) == 0 {
		return e, nil
	}
	// One evaluation counts every candidate's matches and finds the
	// element among them.
	var sb strings.Builder
	sb.WriteString("function() { const t = this, out = [], E = (" + selectorEngineJS + ");\n")
	for _, c := range e.Candidates {
		steps, err := compileSelector(c.Selector)
		if err != nil {
			sb.WriteString("out.push([0, -1]);\n")
			continue
		}
		if steps == nil {
			steps = []selStep{{Op: "css", S: c.Selector}}
		}
		prog, _ := json.Marshal(steps)
		sb.WriteString("try { const m = Array.from(E(" + string(prog) + ", true, false) || []); out.push([m.length, m.indexOf(t)]); } catch (x) { out.push([0, -1]); }\n")
	}
	sb.WriteString("return out; }")
	var counts [][2]int
	if err := b.callOn(ctx, tab, id, sb.String(), nil, &counts); err != nil {
		return e, nil // the element is described; its candidates stay unchecked
	}
	for i := range e.Candidates {
		if i < len(counts) {
			e.Candidates[i].Count, e.Candidates[i].Index = counts[i][0], counts[i][1]
		} else {
			e.Candidates[i].Index = -1
		}
	}
	return e, nil
}

// ElementCandidates lists durable locators for an element, best first:
// role and accessible name, placeholder, test id, visible text, the name
// attribute and the id. Generated-looking ids and test ids are left out,
// and CSS classes are never used.
// soleRoles are the landmark roles a page usually has one of each of.
var soleRoles = map[string]bool{"main": true, "banner": true, "contentinfo": true, "navigation": true, "complementary": true, "search": true}

// ElementCandidates are the selectors that could find an element again,
// most durable first: role and name, label, test id, id, then text.
func ElementCandidates(e Element) []Candidate {
	var out []Candidate
	add := func(kind, sel string) {
		for _, c := range out {
			if c.Selector == sel {
				return
			}
		}
		out = append(out, Candidate{Kind: kind, Selector: sel, Index: -1})
	}
	if e.Role != "" && e.Name != "" && !Generated(e.Name) {
		add("role", "role="+e.Role+"[name="+strconv.Quote(e.Name)+"][exact]")
	}
	if e.Name == "" && soleRoles[e.Role] {
		// A landmark with no name: usually the page's only one.
		add("role", "role="+e.Role)
	}
	if e.Label != "" && e.Role != "" && e.Label != e.Name {
		add("label", "role="+e.Role+"[name="+strconv.Quote(e.Label)+"][exact]")
	}
	if e.Placeholder != "" {
		add("placeholder", e.Tag+"[placeholder="+cssString(e.Placeholder)+"]")
	}
	if e.TestID != "" && !Generated(e.TestID) {
		add("testid", "[data-testid="+cssString(e.TestID)+"]")
	}
	if e.Text != "" && len(e.Text) <= 80 && (e.Role == "link" || e.Role == "button" || e.Role == "tab" || e.Role == "menuitem" || e.Role == "option") {
		add("text", "text="+strconv.Quote(e.Text))
	}
	if e.NameAttr != "" && !Generated(e.NameAttr) && e.Tag != "" {
		add("name", e.Tag+"[name="+cssString(e.NameAttr)+"]")
	}
	if e.ID != "" && !Generated(e.ID) {
		add("id", "[id="+cssString(e.ID)+"]")
	}
	return out
}

// Generated reports whether an id, test id or name looks machine-made, so
// it will change on the next build or render: framework ids (:r1:, ember12,
// mui-123), long hex or digit runs, or hashed suffixes.
func Generated(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, ":") && strings.HasSuffix(s, ":") {
		return true
	}
	digits, hexRun, run := 0, 0, 0
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits++
			run++
		case (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F'):
			run++
		default:
			run = 0
		}
		if run > hexRun {
			hexRun = run
		}
	}
	if digits >= 4 || (hexRun >= 6 && digits >= 2) {
		return true
	}
	lower := strings.ToLower(s)
	for _, p := range []string{"ember", "mui-", "radix-", "headlessui-", "react-select-", "downshift-", "css-", "sc-", "jsx-"} {
		if strings.HasPrefix(lower, p) && digits > 0 {
			return true
		}
	}
	return false
}

// Calls returns the finished XHR and fetch requests with a sequence number
// above after, oldest first, and the cursor to pass as after next time.
func (b *Browser) Calls(after int64) ([]Request, int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Request
	for _, r := range b.requests {
		if r.Seq <= after || (!strings.EqualFold(r.Type, "XHR") && !strings.EqualFold(r.Type, "Fetch")) {
			continue
		}
		out = append(out, *r)
	}
	cursor := b.seq
	for _, r := range b.pending {
		if r.Seq <= cursor {
			cursor = r.Seq - 1 // a request still running is read next time
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Seq < out[j-1].Seq; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, cursor
}

// Sent returns every request with a sequence number above after, of any
// type, answered or still running, oldest first.
func (b *Browser) Sent(after int64) []Request {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Request
	for _, r := range b.requests {
		if r.Seq > after {
			out = append(out, *r)
		}
	}
	for _, r := range b.pending {
		if r.Seq > after {
			out = append(out, *r)
		}
	}
	slices.SortFunc(out, func(x, y Request) int { return cmp.Compare(x.Seq, y.Seq) })
	return out
}

// KeepBodies has each tab's network log keep response bodies, at most
// 8 MiB a tab and 2 MiB a response, so what a recorded step's calls
// answered can be read (ResponseBodyOf), and the request bodies of its XHR
// and fetch calls (callBody). Tabs start keeping none.
func (b *Browser) KeepBodies(ctx context.Context) {
	b.mu.Lock()
	var tabs []*Tab
	for _, t := range b.tabs {
		if !t.bodies && !t.unenabled {
			tabs = append(tabs, t)
		}
	}
	b.mu.Unlock()
	for _, t := range tabs {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := b.c.call(cctx, t.session, "Network.enable", map[string]any{"maxTotalBufferSize": 8 << 20, "maxResourceBufferSize": 2 << 20}, nil)
		cancel()
		if err == nil {
			b.mu.Lock()
			t.bodies = true
			b.mu.Unlock()
		}
	}
}

// callBody is an XHR or fetch call's request body, at most 64 KiB, for a
// tab that keeps bodies (KeepBodies): compile makes the call's template from
// it. Other requests keep only the body's size (PostBytes).
func callBody(raw json.RawMessage) string {
	var p struct {
		Request struct {
			PostData string `json:"postData"`
		} `json:"request"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	if len(p.Request.PostData) > 64<<10 {
		return p.Request.PostData[:64<<10]
	}
	return p.Request.PostData
}

// ResponseBodyOf reads a finished request's response body, at most limit
// bytes of it. Chromium keeps bodies for a while, not forever, so read it
// soon after the request.
func (b *Browser) ResponseBodyOf(ctx context.Context, r Request, limit int) ([]byte, error) {
	tab, err := b.tab(r.Tab)
	if err != nil {
		return nil, err
	}
	var res struct {
		Body          string `json:"body"`
		Base64Encoded bool   `json:"base64Encoded"`
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := b.call(ctx, tab, "Network.getResponseBody", map[string]any{"requestId": r.ID}, &res); err != nil {
		return nil, err
	}
	body := []byte(res.Body)
	if res.Base64Encoded {
		if body, err = base64.StdEncoding.DecodeString(res.Body); err != nil {
			return nil, fmt.Errorf("response body: %w", err)
		}
	}
	if limit > 0 && len(body) > limit {
		return nil, fmt.Errorf("response body is over %d bytes", limit)
	}
	return body, nil
}

// PageValues reads the values a page keeps for its own requests to echo
// back (CSRF tokens): meta tags, hidden inputs and readable cookies whose
// names say token, csrf or xsrf. They stay in memory to be matched against
// a request and are never stored.
func (b *Browser) PageValues(ctx context.Context, tabID string) ([]PageValue, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return nil, err
	}
	var out []PageValue
	err = b.eval(ctx, tab, pageValuesJS, &out)
	return out, err
}

// PageValue is a value a page holds for its own requests (see PageValues).
type PageValue struct {
	Kind  string `json:"kind"` // meta, input or cookie
	Name  string `json:"name"`
	Value string `json:"value"`
}

const pageValuesJS = `(() => {
  const out = [], want = /csrf|xsrf|token|authenticity|nonce/i;
  for (const m of document.querySelectorAll("meta[name][content]")) if (want.test(m.name)) out.push({kind: "meta", name: m.name, value: m.content});
  for (const i of document.querySelectorAll("input[type=hidden][name]")) if (want.test(i.name)) out.push({kind: "input", name: i.name, value: i.value});
  for (const c of document.cookie.split(";")) { const k = c.split("=")[0].trim(); if (k && want.test(k)) out.push({kind: "cookie", name: k, value: decodeURIComponent(c.slice(c.indexOf("=") + 1).trim())}); }
  return out.slice(0, 50);
})()`

// CallSeq is the network log's current sequence number: requests that start
// later have higher numbers.
func (b *Browser) CallSeq() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seq
}

// URL is the tab's current document URL.
func (b *Browser) URL(tabID string) string {
	tab, err := b.tab(tabID)
	if err != nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return tab.URL
}
