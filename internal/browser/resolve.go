// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// StaleError is an element that was on the page and no longer is.
type StaleError struct {
	Target Target
	// Gone is set once a fresh lookup found nothing to replace it.
	Gone string
}

func (e *StaleError) Error() string {
	if e.Gone != "" {
		return e.Gone
	}
	return fmt.Sprintf("element %s no longer exists (the page changed); take a new snapshot", e.Target)
}

// HiddenError is an element that exists but has no box to act on.
type HiddenError struct {
	Target Target
	// Hint names the visible control that likely reveals it.
	Hint string
}

func (e *HiddenError) Error() string {
	if e.Hint != "" {
		return fmt.Sprintf("element %s is hidden (inside a collapsed section or zero-size); %s", e.Target, e.Hint)
	}
	return fmt.Sprintf("element %s is not visible (hidden, collapsed or zero-size), and no control near it looks like one that shows it; take a snapshot to find another way to it", e.Target)
}

var staleTexts = []string{"No node with given id", "No node found for given backend id", "Could not find node with given id",
	"Node is detached", "detached from", "Cannot find context with specified id", "No object with given id", "Could not find node"}

var hiddenTexts = []string{"Could not compute content quads", "Node does not have a layout object", "Could not compute box model"}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// isStale reports an error that means the element went away.
func isStale(err error) bool {
	var se *StaleError
	if errors.As(err, &se) {
		return se.Gone == ""
	}
	return err != nil && containsAny(err.Error(), staleTexts)
}

// isHidden reports an error that means the element has no box.
func isHidden(err error) bool {
	var he *HiddenError
	if errors.As(err, &he) {
		return he.Hint == ""
	}
	return err != nil && containsAny(err.Error(), hiddenTexts)
}

// Plain turns a browser protocol error into words an agent can act on; ok is
// false for errors that are not protocol errors.
func Plain(err error) (string, bool) {
	var ce *Error
	if !errors.As(err, &ce) {
		return "", false
	}
	m := ce.Message + " " + ce.Data
	switch {
	case containsAny(m, staleTexts):
		return "an element the call used is no longer on the page (the page changed); take a new snapshot and use its refs", true
	case containsAny(m, hiddenTexts):
		return "the element is not visible (hidden, collapsed or zero-size); scroll to it or open the section that holds it", true
	case strings.Contains(m, "not focusable"):
		return "the element cannot take keyboard input; take a snapshot to find the input itself", true
	case strings.Contains(m, "invalid URL"), strings.Contains(m, "Cannot navigate"):
		return "that URL is not valid; give a full URL such as https://example.com/path", true
	case containsAny(m, []string{"Target closed", "Session with given id not found", "No target with given id"}):
		return "the tab closed while the call ran; list tabs with the tabs tool", true
	case containsAny(m, []string{"Execution context was destroyed", "Inspected target navigated", "navigated or closed"}):
		return "the page navigated while the call ran; take a new snapshot and try again", true
	case strings.Contains(m, "Invalid parameters"):
		return "the browser rejected the call's arguments; check the values passed", true
	}
	return "the browser could not complete the call on this page; take a new snapshot and try again", true
}

// refMeta is what a snapshot showed for a ref, so the element can be found
// again after the page re-renders it.
type refMeta struct {
	role, name string
	count      int // nodes with this role and name in that snapshot's tree
}

func (m refMeta) String() string {
	if m.name == "" {
		return m.role
	}
	return m.role + " " + quote(m.name, 60)
}

// treeRefs indexes a tree's nodes by backend ID with their role, name and
// how many nodes share both.
func treeRefs(t *axTree) map[int64]refMeta {
	out := make(map[int64]refMeta, len(t.order))
	seen := map[[2]string]int{}
	for _, n := range t.order {
		if n.Ignored || n.Backend == 0 {
			continue
		}
		role := n.Role.str()
		if role == "" || role == "StaticText" || role == "InlineTextBox" {
			continue
		}
		k := [2]string{role, strings.TrimSpace(n.Name.str())}
		out[n.Backend] = refMeta{role: k[0], name: k[1]}
		seen[k]++
	}
	for id, m := range out {
		m.count = seen[[2]string{m.role, m.name}]
		out[id] = m
	}
	return out
}

// maxRefs bounds the refs a tab remembers across snapshots.
const maxRefs = 50000

// remember stores the refs a snapshot showed. Older refs are kept, so a ref
// from an earlier snapshot can still be found again, up to maxRefs.
func (b *Browser) remember(tab *Tab, refs map[int64]refMeta) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if tab.refs == nil || len(tab.refs)+len(refs) > maxRefs {
		tab.refs = make(map[int64]refMeta, len(refs))
	}
	for k, v := range refs {
		tab.refs[k] = v
		delete(tab.old, k)
	}
}

// relocate finds the element a stale ref pointed at in a fresh tree, only
// when the match is certain: the snapshot showed one node with that role
// and name, and the fresh tree has exactly one. Anything else would be a
// guess, so it returns a stale error that lists the candidates.
func (b *Browser) relocate(ctx context.Context, tab *Tab, ref string) (int64, refMeta, error) {
	id, err := ParseRef(ref)
	if err != nil {
		return 0, refMeta{}, err
	}
	b.mu.Lock()
	meta, ok := tab.refs[id]
	b.mu.Unlock()
	if !ok {
		return 0, meta, &StaleError{Target: Target{Ref: ref}, Gone: fmt.Sprintf("element %s is no longer on the page (the page changed since the snapshot that showed it); take a new snapshot", ref)}
	}
	tree, err := b.axTree(ctx, tab, "")
	if err != nil {
		return 0, meta, err
	}
	fresh := treeRefs(tree)
	var same []int64
	for _, n := range tree.order {
		if m, ok := fresh[n.Backend]; ok && m.role == meta.role && m.name == meta.name {
			same = append(same, n.Backend)
		}
	}
	b.mu.Lock()
	if tab.refs == nil {
		tab.refs = map[int64]refMeta{}
	}
	for k, v := range fresh {
		tab.refs[k] = v
		delete(tab.old, k)
	}
	if _, ok := fresh[id]; !ok {
		tab.refs[id] = meta
	}
	b.mu.Unlock()
	if meta.count == 1 && len(same) == 1 {
		return same[0], meta, nil
	}
	return 0, meta, &StaleError{Target: Target{Ref: ref}, Gone: staleChoice(ref, meta, same)}
}

// staleChoice explains why a stale ref was not matched to an element.
func staleChoice(ref string, meta refMeta, same []int64) string {
	gone := fmt.Sprintf("element %s (%s) is no longer on the page", ref, meta)
	switch len(same) {
	case 0:
		return gone + ", and nothing with that role and name replaced it; take a new snapshot"
	case 1:
		return fmt.Sprintf("%s; the snapshot showed %d elements with that role and name and %s is the one left, but it may not be the one you meant; take a new snapshot, or use %s if it is", gone, meta.count, Ref(same[0]), Ref(same[0]))
	}
	var refs []string
	for _, n := range same[:min(len(same), 8)] {
		refs = append(refs, Ref(n))
	}
	list := strings.Join(refs, ", ")
	if len(same) > 8 {
		list += ", …"
	}
	return fmt.Sprintf("%s; %d elements now have that role and name (%s), so which one it was is not certain; take a new snapshot and pick one", gone, len(same), list)
}

// retry runs an action on a target; if the element went stale it looks the
// element up again once (a selector is re-queried, a ref is found by role
// and name in a fresh tree) and runs the action again.
func (b *Browser) retry(ctx context.Context, tab *Tab, t Target, act func(Target) error) error {
	err := act(t)
	if err == nil || !isStale(err) {
		return err
	}
	next := t
	if t.Ref != "" {
		id, _, rerr := b.relocate(ctx, tab, t.Ref)
		if rerr != nil {
			return rerr
		}
		next = Target{Ref: Ref(id)}
	}
	if err := act(next); err != nil {
		if isStale(err) {
			return &StaleError{Target: t, Gone: fmt.Sprintf("element %s keeps disappearing as the page re-renders; wait for the page to settle (wait_for), then take a new snapshot", t)}
		}
		return err
	}
	return nil
}

// TabBusyWait is how long a call waits for a tab another call is acting
// on. It covers a navigate that is still loading (30 s by default); past it
// the call fails with a BusyError instead of waiting on a call that may
// never end, such as a capture of a page that does not paint.
var TabBusyWait = 30 * time.Second

// BusyError is a call that gave up waiting for a tab another call holds.
type BusyError struct {
	Tab  string
	Held time.Duration // how long the other call had held the tab
}

func (e *BusyError) Error() string {
	return fmt.Sprintf("tab %s is still busy with an earlier call that has run for %s; tabs, wait_for and handle_dialog still answer. Try again shortly, open the page in a new tab (tabs action=open), or release the session",
		e.Tab, e.Held.Round(time.Second))
}

// acquire returns a tab once no other call is acting on it, and holds it
// until release: two calls on one tab never interleave keystrokes or
// clicks, and a read waits while navigate loads a new page. handle_dialog,
// wait_for and the tab and page queries do not take it, so a dialog an
// action is blocked on can always be answered. It waits at most
// TabBusyWait.
func (b *Browser) acquire(ctx context.Context, tabID string) (*Tab, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	if tab.busy == nil {
		tab.busy = make(chan struct{}, 1)
	}
	busy := tab.busy
	b.mu.Unlock()
	timer := time.NewTimer(TabBusyWait)
	defer timer.Stop()
	select {
	case busy <- struct{}{}:
		b.mu.Lock()
		tab.heldSince = time.Now()
		b.mu.Unlock()
		return tab, nil
	case <-timer.C:
		b.mu.Lock()
		held := time.Since(tab.heldSince)
		b.mu.Unlock()
		return nil, &BusyError{Tab: tab.ID, Held: held}
	case <-ctx.Done():
		return nil, fmt.Errorf("tab %s is busy with another call that has not finished: %w", tab.ID, ctx.Err())
	}
}

// release lets the next call act on a tab acquire returned.
func (b *Browser) release(tab *Tab) {
	b.mu.Lock()
	busy := tab.busy
	b.mu.Unlock()
	<-busy
}

const scrollCenterJS = `function() { this.scrollIntoView({block: "center", inline: "center", behavior: "instant"}); }`

// expanderJS finds the visible control that most likely reveals a hidden
// element (this): a closed <details>' summary, a control whose
// aria-controls names a hidden ancestor, a collapsed aria-expanded control,
// or a button whose words say it shows more.
const expanderJS = `function() {
  const vis = e => { const r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0 && getComputedStyle(e).visibility !== "hidden"; };
  const words = /more|filter|advanced|show|expand|option|toggle|open|all|menu|details|refine/i;
  const label = c => (c.textContent || "") + " " + (c.getAttribute("aria-label") || "") + " " + (c.getAttribute("title") || "");
  const controls = '[aria-expanded="false"], summary, button, [role=button], a[href="#"], [data-toggle], [data-bs-toggle]';
  // Words from the input itself ("search" in placeholder="Search products")
  // pick out the control that belongs to it over any other collapsed one.
  const hint = [this.name, this.id, this.placeholder, this.getAttribute("aria-label")].join(" ").toLowerCase().match(/[a-z]{3,}/g) || [];
  const hinted = c => { const l = label(c).toLowerCase(); return hint.some(w => l.includes(w)); };
  let depth = 0;
  for (let a = this; a && a !== document.documentElement && depth < 12; a = a.parentElement, depth++) {
    if (a.tagName === "DETAILS" && !a.open) { const s = a.querySelector(":scope > summary"); if (s && vis(s)) return s; }
    if (a.id) { for (const c of document.querySelectorAll('[aria-controls]')) if (c.getAttribute("aria-controls").split(/\s+/).includes(a.id) && vis(c)) return c; }
    for (let s = a.previousElementSibling, n = 0; s && n < 3; s = s.previousElementSibling, n++) {
      if (!vis(s)) continue;
      const c = s.matches(controls) ? s : [...s.querySelectorAll(controls)].filter(vis).pop();
      if (c && (hinted(c) || c.getAttribute("aria-expanded") === "false" || c.tagName === "SUMMARY" || words.test(label(c)))) return c;
    }
    if (vis(a) && a !== document.body) {
      const cands = [...a.querySelectorAll(controls)].filter(c => vis(c) && !c.contains(this));
      const c = cands.find(hinted) || cands.find(c => c.getAttribute("aria-expanded") === "false") || cands.find(c => c.tagName === "SUMMARY") || cands.find(c => words.test(label(c)));
      if (c) return c;
    }
  }
  return null;
}`

// describeJS names an element the way a snapshot line would.
const describeJS = `function() {
  const role = this.getAttribute("role") || ({BUTTON: "button", SUMMARY: "summary", A: "link", INPUT: "input"})[this.tagName] || this.tagName.toLowerCase();
  const name = (this.getAttribute("aria-label") || this.textContent || this.value || "").replace(/\s+/g, " ").trim().slice(0, 60);
  return name ? role + " " + JSON.stringify(name) : role;
}`

// callOnElem runs fn with the element as this and returns the backend ID
// of the element fn returns (0 for none).
func (b *Browser) callOnElem(ctx context.Context, tab *Tab, backend int64, fn string, args []any) (int64, error) {
	var res struct {
		Object remoteObject `json:"object"`
	}
	if err := b.call(ctx, tab, "DOM.resolveNode", map[string]any{"backendNodeId": backend}, &res); err != nil {
		return 0, err
	}
	defer b.c.send(tab.session, "Runtime.releaseObject", map[string]any{"objectId": res.Object.ObjectID})
	callArgs := make([]map[string]any, len(args))
	for i, a := range args {
		callArgs[i] = map[string]any{"value": a}
	}
	var r struct {
		Result remoteObject `json:"result"`
	}
	if err := b.call(ctx, tab, "Runtime.callFunctionOn", map[string]any{"objectId": res.Object.ObjectID, "functionDeclaration": fn,
		"arguments": callArgs, "awaitPromise": true}, &r); err != nil {
		return 0, err
	}
	if r.Result.ObjectID == "" {
		return 0, nil
	}
	defer b.c.send(tab.session, "Runtime.releaseObject", map[string]any{"objectId": r.Result.ObjectID})
	var d struct {
		Node struct {
			BackendNodeID int64 `json:"backendNodeId"`
		} `json:"node"`
	}
	if err := b.call(ctx, tab, "DOM.describeNode", map[string]any{"objectId": r.Result.ObjectID}, &d); err != nil {
		return 0, err
	}
	return d.Node.BackendNodeID, nil
}

// hiddenError explains a hidden element, naming the control that likely
// reveals it.
func (b *Browser) hiddenError(ctx context.Context, tab *Tab, id int64, t Target) error {
	he := &HiddenError{Target: t}
	if exp, err := b.callOnElem(ctx, tab, id, expanderJS, nil); err == nil && exp != 0 {
		var desc string
		_ = b.callOn(ctx, tab, exp, describeJS, nil, &desc)
		he.Hint = fmt.Sprintf("it is likely shown by %s [ref=%s]: click that first, then retry", desc, Ref(exp))
	}
	return he
}

// center returns the middle of an element's first non-empty box, in
// viewport coordinates; ok is false when it has none.
func (b *Browser) center(ctx context.Context, tab *Tab, id int64) (float64, float64, bool, error) {
	var q struct {
		Quads [][]float64 `json:"quads"`
	}
	if err := b.call(ctx, tab, "DOM.getContentQuads", map[string]any{"backendNodeId": id}, &q); err != nil {
		if containsAny(err.Error(), hiddenTexts) {
			return 0, 0, false, nil
		}
		return 0, 0, false, err
	}
	for _, quad := range q.Quads {
		if len(quad) != 8 {
			continue
		}
		x := (quad[0] + quad[2] + quad[4] + quad[6]) / 4
		y := (quad[1] + quad[3] + quad[5] + quad[7]) / 4
		w, h := quad[2]-quad[0], quad[5]-quad[1]
		if w*h >= 1 {
			return x, y, true, nil
		}
	}
	return 0, 0, false, nil
}

// scrollCenter scrolls an element to the middle of the viewport.
func (b *Browser) scrollCenter(ctx context.Context, tab *Tab, id int64) {
	if b.callOn(ctx, tab, id, scrollCenterJS, nil, nil) == nil {
		time.Sleep(80 * time.Millisecond)
	}
}

// clickNode clicks the middle of an element with the mouse.
func (b *Browser) clickNode(ctx context.Context, tab *Tab, id int64) error {
	_ = b.call(ctx, tab, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": id}, nil)
	x, y, ok, err := b.center(ctx, tab, id)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("not visible")
	}
	if err := b.mouse(ctx, tab, "mouseMoved", x, y, nil); err != nil {
		return err
	}
	ev := map[string]any{"button": "left", "clickCount": 1}
	if err := b.mouse(ctx, tab, "mousePressed", x, y, ev); err != nil {
		return err
	}
	return b.mouse(ctx, tab, "mouseReleased", x, y, ev)
}

// ariaPopups are the containers a dropdown's options open in.
const ariaPopups = "[role=listbox], [role=menu], [role=tree], [role=grid], [role=dialog], ul[class*=option], ul[class*=menu], div[class*=menu], div[class*=options], div[class*=dropdown]"

const ariaVisJS = "const vis = e => { const r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0 && getComputedStyle(e).visibility !== \"hidden\"; };"

// ariaMarkJS notes the popups visible before the control opens, so the
// option search afterwards takes only popups that the opening click showed.
const ariaMarkJS = "function() { " + ariaVisJS + " window[Symbol.for(\"openbase.popups\")] = new Set([...document.querySelectorAll(\"" + ariaPopups + "\")].filter(vis)); }"

// ariaOptionJS finds, for a custom dropdown (this), the visible option whose
// label matches want. It looks only in the control's own popup: the
// elements aria-controls and aria-owns name and the control itself, plus,
// once opened is true, popups that became visible since ariaMarkJS ran.
// Options with an option role win over list items. An exact label wins;
// a partial one counts only inside the control's own popup, so an
// unrelated menu on the page is never picked.
const ariaOptionJS = "function(want, opened) {\n" + ariaVisJS + `
  const norm = s => (s || "").replace(/\s+/g, " ").trim();
  const own = [];
  for (const a of ["aria-controls", "aria-owns"]) for (const id of (this.getAttribute(a) || "").split(/\s+/)) { const e = id && document.getElementById(id); if (e) own.push(e); }
  own.push(this);
  const scopes = own.map(e => [e, true]);
  if (opened) {
    const before = window[Symbol.for("openbase.popups")] || new Set();
    for (const e of document.querySelectorAll(` + "\"" + ariaPopups + "\"" + `)) {
      if (vis(e) && !before.has(e) && !own.some(o => o === e || o.contains(e))) scopes.push([e, false]);
    }
  }
  const w = norm(want).toLowerCase();
  let partial = null;
  for (const [s, mine] of scopes) {
    let opts = s.querySelectorAll('[role=option], [role=menuitem], [role=menuitemradio], [role=menuitemcheckbox], [role=treeitem], [role=gridcell]');
    if (!opts.length) opts = s.querySelectorAll('li, [class*=option]');
    for (const o of opts) {
      if (!vis(o)) continue;
      const l = norm(o.getAttribute("aria-label") || o.textContent).toLowerCase();
      const v = (o.getAttribute("data-value") || o.getAttribute("value") || "").toLowerCase();
      if (l === w || v === w) return o;
      if (mine && !partial && w && l.includes(w)) partial = o;
    }
  }
  return partial;
}`

// ariaKindJS says whether this is a custom dropdown select_option can
// drive: "combobox", "listbox", "input" (a text combobox) or "".
const ariaKindJS = `function() {
  const role = (this.getAttribute("role") || "").toLowerCase();
  if (role === "listbox" || role === "menu") return "listbox";
  if (role === "combobox" || this.getAttribute("aria-haspopup") || this.hasAttribute("aria-expanded")) return this.tagName === "INPUT" ? "input" : "combobox";
  if (this.tagName === "INPUT" && this.hasAttribute("list")) return "input";
  if (this.closest('[role=combobox]')) return "combobox";
  // A wrapper around one combobox control (ng-select, react-select): open it by clicking the wrapper.
  if (this.querySelectorAll('[role=combobox], [aria-haspopup=listbox]').length === 1) return "combobox";
  return "";
}`

// selectARIA picks options of a custom (ARIA) dropdown by label: it opens
// the control, then clicks the option that matches each value.
func (b *Browser) selectARIA(ctx context.Context, tab *Tab, id int64, t Target, values []string) ([]string, bool, error) {
	var kind string
	if err := b.callOn(ctx, tab, id, ariaKindJS, nil, &kind); err != nil || kind == "" {
		return nil, false, err
	}
	var picked []string
	for _, v := range values {
		opt, _ := b.callOnElem(ctx, tab, id, ariaOptionJS, []any{v, false})
		if opt == 0 && kind != "listbox" {
			_ = b.callOn(ctx, tab, id, ariaMarkJS, nil, nil)
			if err := b.clickNode(ctx, tab, id); err != nil {
				return nil, true, b.hiddenError(ctx, tab, id, t)
			}
			for i := 0; i < 10 && opt == 0; i++ {
				time.Sleep(150 * time.Millisecond)
				opt, _ = b.callOnElem(ctx, tab, id, ariaOptionJS, []any{v, true})
				if opt == 0 && i == 2 && kind == "input" {
					// A text combobox lists options as you type.
					_ = b.call(ctx, tab, "Input.insertText", map[string]any{"text": v}, nil)
				}
			}
		}
		if opt == 0 {
			return picked, true, fmt.Errorf("opened %s but no visible option matches %q; take a snapshot while it is open to see its options", t, v)
		}
		var label string
		_ = b.callOn(ctx, tab, opt, `function() { return (this.getAttribute("aria-label") || this.textContent || "").replace(/\s+/g, " ").trim(); }`, nil, &label)
		if err := b.clickNode(ctx, tab, opt); err != nil {
			return picked, true, fmt.Errorf("found option %q of %s but could not click it: %w", label, t, err)
		}
		picked = append(picked, label)
		time.Sleep(150 * time.Millisecond)
	}
	return picked, true, nil
}
