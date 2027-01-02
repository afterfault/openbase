// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/privacy"
)

// Target names an element by snapshot ref or CSS selector.
type Target struct {
	Ref      string `json:"ref,omitempty" jsonschema:"element ref from snapshot, like e42"`
	Selector string `json:"selector,omitempty" jsonschema:"CSS or Playwright-style selector (button:has-text('Save'), text=Sign in, role=button[name='Save']), used when no ref is given"`
	// Wait is how long to wait for the element to appear, show and not be
	// covered (DefaultWait when zero, at most MaxWait).
	Wait time.Duration `json:"-"`
}

// DefaultWait is how long an element tool waits for its element to appear
// and be ready to act on; MaxWait bounds a per-call wait.
const (
	DefaultWait = 3 * time.Second
	MaxWait     = 30 * time.Second
)

// pollEvery is how often a waiting lookup looks again.
const pollEvery = 100 * time.Millisecond

func (t Target) deadline() time.Time {
	w := t.Wait
	if w <= 0 {
		w = DefaultWait
	}
	return time.Now().Add(min(w, MaxWait))
}

// sleepUntil waits pollEvery, or less when the deadline is nearer; false
// means the deadline or the context ended.
func sleepUntil(ctx context.Context, deadline time.Time) bool {
	d := min(pollEvery, time.Until(deadline))
	if d <= 0 {
		return false
	}
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}

func (t Target) String() string {
	if t.Ref != "" {
		return t.Ref
	}
	return jsString(t.Selector)
}

func jsString(s string) string { b, _ := json.Marshal(s); return string(b) }

// NoMatchError is a selector that matches nothing, with the elements closest
// to what it asked for or, when none are close, selectors for the page's
// main landmarks, for the caller to try instead.
type NoMatchError struct {
	Selector string
	// Closest are elements whose role and name share the words the selector
	// asked for, as "role "name" [ref=eN]", nearest first.
	Closest    []string
	Candidates []string
	// Waited is how long the lookup waited for a match.
	Waited time.Duration
	// Frames are cross-origin frames on the page, which selectors cannot
	// search.
	Frames []string
}

func (e *NoMatchError) Error() string {
	msg := "no element matches selector " + jsString(e.Selector)
	if e.Waited > 0 {
		msg += fmt.Sprintf(" (waited %.1f s)", e.Waited.Seconds())
	}
	if len(e.Frames) > 0 {
		msg += "; the page has cross-origin frames that selectors cannot search (" + strings.Join(e.Frames, ", ") +
			"): to act inside one, navigate to its URL"
	}
	if len(e.Closest) > 0 {
		msg += "; closest on this page: " + strings.Join(e.Closest, ", ") + " (use one of these refs, or take a snapshot)"
	} else if len(e.Candidates) > 0 {
		msg += "; selectors that match on this page: " + strings.Join(e.Candidates, ", ") + " (or take a snapshot and use a ref)"
	} else {
		msg += "; take a snapshot and use a ref"
	}
	return msg
}

// landmarksJS lists up to 5 selectors for the page's main landmarks that
// match an element: main content first, then headings, navigation, forms
// and the footer.
const landmarksJS = `(() => {
  const out = [];
  const add = (sel) => { if (out.length < 5 && !out.includes(sel) && document.querySelector(sel)) out.push(sel); };
  ["main", "[role=main]", "article", "#content", "#main", "h1", "nav", "form", "table", "footer"].forEach(add);
  for (const el of document.querySelectorAll("body [id]")) {
    if (out.length >= 5) break;
    if (/^[A-Za-z][\w-]*$/.test(el.id) && (el.innerText || "").length > 200) add("#" + el.id);
  }
  return out;
})()`

// crossFramesJS lists up to 3 cross-origin frames on the page (in the
// document, open shadow roots and same-origin frames), by URL.
const crossFramesJS = `(() => {
  const out = [];
  const walk = root => {
    for (const e of root.querySelectorAll("*")) {
      if (out.length >= 3) return;
      if (e.shadowRoot) walk(e.shadowRoot);
      if (e.tagName !== "IFRAME" && e.tagName !== "FRAME") continue;
      let d = null;
      try { d = e.contentDocument; } catch (_) {}
      if (d && d.documentElement) walk(d);
      else if (/^https?:/.test(e.src)) out.push(JSON.stringify(e.src.slice(0, 120)));
    }
  };
  walk(document);
  return out;
})()`

// staleError explains a ref that no longer resolves.
func staleError(t Target, err error) error {
	msg := err.Error()
	switch {
	case containsAny(msg, staleTexts):
		return &StaleError{Target: t}
	case containsAny(msg, hiddenTexts):
		return &HiddenError{Target: t}
	}
	return err
}

// node resolves a target to a backend node ID; a selector waits for a
// visible match (see find).
func (b *Browser) node(ctx context.Context, tab *Tab, t Target) (int64, error) {
	return b.nodeBy(ctx, tab, t, t.deadline())
}

func (b *Browser) nodeBy(ctx context.Context, tab *Tab, t Target, deadline time.Time) (int64, error) {
	if t.Ref != "" {
		id, err := ParseRef(t.Ref)
		if err != nil {
			return 0, err
		}
		b.mu.Lock()
		_, known := tab.refs[id]
		earlier := tab.old[id]
		a, aliased := tab.alias[id]
		_, here := tab.refs[a]
		b.mu.Unlock()
		if aliased && here && !known {
			// A ref from a landmark an earlier page showed, which this
			// page's view said is the same as before (seen.go).
			return a, nil
		}
		if seq, _ := splitRef(id); earlier && !known && seq != 0 {
			return 0, errFrameGone(id)
		}
		if earlier && !known {
			return 0, &StaleError{Target: t, Gone: fmt.Sprintf("element %s was on an earlier page: the tab has navigated since the snapshot that showed it; take a new snapshot and use its refs", t.Ref)}
		}
		return id, nil
	}
	if t.Selector == "" {
		return 0, errors.New(TargetHelp)
	}
	return b.find(ctx, tab, t, deadline)
}

// find resolves a selector, waiting until the deadline for a visible match.
// At the deadline it settles for a hidden match, so the caller can say what
// hides it; with none it reports what does match on the page.
func (b *Browser) find(ctx context.Context, tab *Tab, t Target, deadline time.Time) (int64, error) {
	start := time.Now()
	strict, err := findExpr(t.Selector, true)
	if err != nil {
		return 0, err
	}
	loose, _ := findExpr(t.Selector, false)
	var r struct {
		Result           remoteObject `json:"result"`
		ExceptionDetails *struct {
			Exception remoteObject `json:"exception"`
		} `json:"exceptionDetails"`
	}
	for {
		waiting := time.Now().Before(deadline)
		expr := loose
		if waiting {
			expr = strict
		}
		r.Result, r.ExceptionDetails = remoteObject{}, nil
		if err := b.call(ctx, tab, "Runtime.evaluate", map[string]any{"expression": expr}, &r); err != nil {
			return 0, err
		}
		if r.ExceptionDetails != nil {
			desc, _, _ := strings.Cut(r.ExceptionDetails.Exception.Description, "\n")
			return 0, fmt.Errorf("invalid selector %s: %s; %s", jsString(t.Selector), desc, selectorHelp)
		}
		if r.Result.ObjectID != "" || !waiting {
			break
		}
		if !sleepUntil(ctx, deadline) && ctx.Err() != nil {
			return 0, ctx.Err()
		}
	}
	if r.Result.ObjectID == "" {
		ne := &NoMatchError{Selector: t.Selector, Waited: time.Since(start).Round(100 * time.Millisecond)}
		if tree, err := b.axTree(ctx, tab, ""); err == nil {
			ne.Closest = b.closest(tree, tab, t.Selector)
		}
		if len(ne.Closest) == 0 {
			_ = b.eval(ctx, tab, landmarksJS, &ne.Candidates)
		}
		_ = b.eval(ctx, tab, crossFramesJS, &ne.Frames)
		return 0, ne
	}
	defer b.releaseObject(tab, r.Result.ObjectID)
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

// callOn runs fn (a JavaScript function source) with the element as this.
func (b *Browser) callOn(ctx context.Context, tab *Tab, backend int64, fn string, args []any, out any) error {
	var res struct {
		Object remoteObject `json:"object"`
	}
	if err := b.call(ctx, tab, "DOM.resolveNode", map[string]any{"backendNodeId": backend}, &res); err != nil {
		return err
	}
	defer b.releaseObject(tab, res.Object.ObjectID)
	callArgs := make([]map[string]any, len(args))
	for i, a := range args {
		callArgs[i] = map[string]any{"value": a}
	}
	var r struct {
		Result           remoteObject `json:"result"`
		ExceptionDetails *struct {
			Text      string       `json:"text"`
			Exception remoteObject `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := b.call(ctx, tab, "Runtime.callFunctionOn", map[string]any{"objectId": res.Object.ObjectID, "functionDeclaration": fn,
		"arguments": callArgs, "returnByValue": true, "awaitPromise": true}, &r); err != nil {
		return err
	}
	if r.ExceptionDetails != nil {
		return errors.New(r.ExceptionDetails.Exception.Description + r.ExceptionDetails.Text)
	}
	if out != nil && len(r.Result.Value) > 0 {
		return json.Unmarshal(r.Result.Value, out)
	}
	return nil
}

// topAtJS finds the element that receives a click at (x, y), inside open
// shadow roots too; within reports whether a is b or inside it, across shadow
// boundaries.
const topAtJS = `
  const topAt = (x, y) => {
    let e = document.elementFromPoint(x, y);
    while (e && e.shadowRoot) { const d = e.shadowRoot.elementFromPoint(x, y); if (!d || d === e) break; e = d; }
    return e;
  };
  const within = (a, b) => { for (let n = a; n; n = n.parentNode || n.host) if (n === b) return true; return false; };`

const hitTestJS = `function(x, y) {
  if (window !== window.top) return "";` + topAtJS + `
  const e = topAt(x, y);
  if (!e || within(e, this) || within(this, e)) return "";
  if (this.labels) for (const l of this.labels) if (within(e, l)) return "";
  let d = e.tagName.toLowerCase();
  if (e.id) d += "#" + e.id;
  if (typeof e.className === "string" && e.className.trim()) d += "." + e.className.trim().split(/\s+/).slice(0, 2).join(".");
  const t = (e.innerText || "").trim().replace(/\s+/g, " ").slice(0, 60);
  return t ? d + " (" + JSON.stringify(t) + ")" : d;
}`

// point scrolls an element into view and returns its center in viewport
// coordinates.
func (b *Browser) point(ctx context.Context, tab *Tab, t Target) (int64, float64, float64, error) {
	id, x, y, _, err := b.pointBy(ctx, tab, t, t.deadline())
	return id, x, y, err
}

// pointBy is point with a deadline shared with the caller, which it also
// returns: an element that has no box yet (still rendering or animating in)
// is looked at again until then.
func (b *Browser) pointBy(ctx context.Context, tab *Tab, t Target, deadline time.Time) (int64, float64, float64, time.Time, error) {
	id, err := b.nodeBy(ctx, tab, t, deadline)
	if err != nil {
		return 0, 0, 0, deadline, err
	}
	x, y, err := b.box(ctx, tab, t, id, deadline)
	if err == nil {
		b.framePainted(ctx, tab, id)
	}
	return id, x, y, deadline, err
}

// box scrolls an element into view and returns its center, waiting until
// the deadline for it to get a box.
func (b *Browser) box(ctx context.Context, tab *Tab, t Target, id int64, deadline time.Time) (float64, float64, error) {
	for {
		x, y, ok, err := b.boxOnce(ctx, tab, t, id)
		if err != nil || ok {
			return x, y, err
		}
		if !sleepUntil(ctx, deadline) {
			return 0, 0, b.hiddenError(ctx, tab, id, t)
		}
	}
}

func (b *Browser) boxOnce(ctx context.Context, tab *Tab, t Target, id int64) (float64, float64, bool, error) {
	if err := b.call(ctx, tab, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": id}, nil); err != nil {
		if err := staleError(t, err); !isHidden(err) {
			return 0, 0, false, err
		}
	}
	x, y, ok, err := b.center(ctx, tab, id)
	if err != nil {
		return 0, 0, false, staleError(t, err)
	}
	if !ok {
		// Off-screen or lazily laid out: bring it to the middle and look again.
		b.scrollCenter(ctx, tab, id)
		if x, y, ok, err = b.center(ctx, tab, id); err != nil {
			return 0, 0, false, staleError(t, err)
		}
	}
	return x, y, ok, nil
}

// TargetHelp is the error for an element tool called without an element.
const TargetHelp = "pass the element as ref (from snapshot, like ref: \"e42\") or as selector " +
	"(CSS like selector: \"#email\", or Playwright-style like selector: \"button:has-text('Save')\" or \"role=button[name='Save']\")"

// coveredBy names the element covering the target's point, or "".
func (b *Browser) coveredBy(ctx context.Context, tab *Tab, id int64, x, y float64) string {
	var cover string
	if err := b.callOn(ctx, tab, id, hitTestJS, []any{x, y}, &cover); err != nil {
		return ""
	}
	return cover
}

// CoveredError is a click that another element would take: the target's
// center is under it. Dismiss names the buttons that likely close it (a
// cookie banner's or a dialog's), as refs; none is clicked.
type CoveredError struct {
	Target  Target
	Cover   string
	Dismiss []string
}

func (e *CoveredError) Error() string {
	msg := fmt.Sprintf("element %s is covered by %s at its center", e.Target, e.Cover)
	if len(e.Dismiss) == 0 {
		return msg + "; close or scroll past it first, or pass force=true"
	}
	msg += "; it looks like a banner or dialog, likely closed by " + e.Dismiss[0]
	if len(e.Dismiss) > 1 {
		msg += " (its other buttons: " + strings.Join(e.Dismiss[1:], ", ") + ")"
	}
	return msg + ": click one, then retry; or pass force=true"
}

// dismissJS returns the i-th most likely button to close what covers the
// element (this) at (x, y): the outermost fixed, sticky or dialog layer
// around the covering element that does not hold the target, else an open
// dialog or banner on the page. Close buttons rank first, then accept, then
// reject. It only finds them; it clicks nothing.
const dismissJS = `function(x, y, i) {` + topAtJS + `
  const top = topAt(x, y);
  if (!top) return null;
  const target = this;
  const norm = s => (s || "").replace(/\s+/g, " ").trim();
  const up = n => n.parentElement || (n.parentNode && n.parentNode.host) || null;
  const vis = e => { const r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0 && getComputedStyle(e).visibility !== "hidden"; };
  const layer = a => {
    const cs = getComputedStyle(a), role = a.getAttribute("role");
    return cs.position === "fixed" || cs.position === "sticky" || role === "dialog" || role === "alertdialog" || a.getAttribute("aria-modal") === "true" || a.tagName === "DIALOG";
  };
  const roots = [];
  let outer = null;
  for (let a = top; a && a !== document.body && a !== document.documentElement; a = up(a)) if (layer(a) && !within(target, a)) outer = a;
  if (outer) roots.push(outer);
  const deep = (root, sel) => {
    const out = [...root.querySelectorAll(sel)];
    if (root.shadowRoot) out.push(...deep(root.shadowRoot, sel));
    for (const e of root.querySelectorAll("*")) if (e.shadowRoot) out.push(...deep(e.shadowRoot, sel));
    return out;
  };
  const banners = 'dialog[open], [role=dialog], [role=alertdialog], [aria-modal=true], [id*=cookie i], [class*=cookie i], [id*=consent i], [class*=consent i], [class*=modal i], [class*=popup i], [class*=newsletter i], [class*=overlay i]';
  for (const e of deep(document, banners)) if (vis(e) && !within(target, e) && !roots.some(r => within(e, r))) roots.push(e);
  const label = c => norm([c.getAttribute("aria-label"), c.textContent, c.getAttribute("title"), c.tagName === "INPUT" ? c.value : ""].filter(Boolean).join(" ")).toLowerCase();
  const marks = c => (((typeof c.className === "string") ? c.className : "") + " " + c.id).toLowerCase();
  const score = c => {
    const l = label(c);
    if (l.length > 40) return 0;
    if (/^(?:[×✕✖╳x]|close\b.*|dismiss\b.*|no,? thanks.*|not now|maybe later|skip\b.*|cancel)$/.test(l)) return 3;
    if (l.length < 3 && /close|dismiss/.test(marks(c))) return 3;
    if (/\b(?:accept|agree|allow|got it|okay|ok|i understand|understood|continue|consent)\b/.test(l)) return 2;
    if (/\b(?:reject|decline|deny|refuse|disagree)\b|necessary only|only necessary|essential only|only essential/.test(l)) return 1;
    return 0;
  };
  const controls = 'button, [role=button], a, input[type=button], input[type=submit], [aria-label], [class*=close i]';
  const seen = new Set(), found = [];
  roots.forEach((r, ri) => {
    for (const c of [r, ...deep(r, controls)]) {
      if (seen.has(c) || !c.matches(controls) || !vis(c) || within(target, c)) continue;
      seen.add(c);
      const s = score(c);
      if (s > 0) found.push({c, s, ri, n: found.length});
    }
  });
  found.sort((a, b) => a.ri - b.ri || b.s - a.s || a.n - b.n);
  return found[i] ? found[i].c : null;
}`

// coveredError says what covers the target and names, as refs, the buttons
// most likely to close it.
func (b *Browser) coveredError(ctx context.Context, tab *Tab, id int64, x, y float64, t Target, cover string) error {
	ce := &CoveredError{Target: t, Cover: cover}
	for i := range 3 {
		c, err := b.callOnElem(ctx, tab, id, dismissJS, []any{x, y, i})
		if err != nil || c == 0 {
			break
		}
		var desc string
		_ = b.callOn(ctx, tab, c, describeJS, nil, &desc)
		ce.Dismiss = append(ce.Dismiss, fmt.Sprintf("%s [ref=%s]", desc, Ref(c)))
	}
	return ce
}

func (b *Browser) mouse(ctx context.Context, tab *Tab, kind string, x, y float64, extra map[string]any) error {
	p := map[string]any{"type": kind, "x": x, "y": y}
	for k, v := range extra {
		p[k] = v
	}
	if err := b.call(ctx, tab, "Input.dispatchMouseEvent", p, nil); err != nil {
		return err
	}
	action := map[string]string{"mouseMoved": "move", "mousePressed": "down", "mouseReleased": "up", "mouseWheel": "scroll"}[kind]
	b.mu.Lock()
	switch action {
	case "down":
		tab.pressed = true
	case "up":
		tab.pressed = false
	case "move":
		if tab.pressed {
			action = "drag"
		}
	}
	b.mu.Unlock()
	if action != "" {
		b.notePointer(tab, action, x, y)
	}
	return nil
}

// notePointer reports the agent's pointer at x, y (CSS pixels of the tab's
// viewport).
func (b *Browser) notePointer(tab *Tab, action string, x, y float64) {
	b.note("pointer", map[string]any{"tab": tab.ID, "pageId": tab.TargetID, "action": action, "x": math.Round(x*10) / 10, "y": math.Round(y*10) / 10})
}

// ClickOptions tune a click.
type ClickOptions struct {
	Button string // left (default), right, middle
	Double bool
	Force  bool // click even if another element covers the target
}

// Click clicks an element's center.
func (b *Browser) Click(ctx context.Context, tabID string, t Target, o ClickOptions) error {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return err
	}
	defer b.release(tab)
	b.expectHandler(tab)
	return b.retry(ctx, tab, t, func(t Target) error { return b.click(ctx, tab, t, o) })
}

// expectHandler marks the tab's next Settle as following an action that
// usually runs a page handler.
func (b *Browser) expectHandler(tab *Tab) {
	b.mu.Lock()
	tab.handler = true
	b.mu.Unlock()
}

// expectInput marks the tab's next Settle as following text put into a
// field: if the field is a search box, its change report waits longer for
// the page's search to start (searchGrace).
func (b *Browser) expectInput(tab *Tab) {
	b.mu.Lock()
	tab.typed = true
	b.mu.Unlock()
}

func (b *Browser) click(ctx context.Context, tab *Tab, t Target, o ClickOptions) error {
	id, x, y, deadline, err := b.pointBy(ctx, tab, t, t.deadline())
	if err != nil {
		return err
	}
	if !o.Force {
		if cover := b.coveredBy(ctx, tab, id, x, y); cover != "" {
			// A sticky header or footer often covers an element scrolled to
			// the edge: bring it to the middle and look again. An overlay
			// that is going away (a spinner, a closing menu) gets until the
			// deadline.
			b.scrollCenter(ctx, tab, id)
			for {
				if nx, ny, ok, err := b.center(ctx, tab, id); err == nil && ok {
					x, y = nx, ny
				}
				if cover = b.coveredBy(ctx, tab, id, x, y); cover == "" {
					break
				}
				if !sleepUntil(ctx, deadline) {
					return b.coveredError(ctx, tab, id, x, y, t, cover)
				}
			}
		}
	}
	button := o.Button
	if button == "" {
		button = "left"
	}
	clicks := 1
	if o.Double {
		clicks = 2
	}
	x, y = b.aim(x, y)
	if err := b.moveTo(ctx, tab, x, y); err != nil {
		return err
	}
	for i := 1; i <= clicks; i++ {
		ev := map[string]any{"button": button, "clickCount": i}
		b.pause(ctx, 60, 160)
		if err := b.mouse(ctx, tab, "mousePressed", x, y, ev); err != nil {
			return err
		}
		b.pause(ctx, 50, 120)
		if err := b.mouse(ctx, tab, "mouseReleased", x, y, ev); err != nil {
			return err
		}
	}
	b.notePointer(tab, "click", x, y)
	return nil
}

// DragOptions say where a drag ends: on Target's center, or DX and DY
// pixels from where it starts.
type DragOptions struct {
	Target Target
	DX, DY float64
	Steps  int // mouse moves between press and release (default 12)
}

// dragArmJS starts watching for HTML5 drag events on the page: whether the
// drag started (dragstart) and whether anything handled a drop.
const dragArmJS = `function() {
  const k = Symbol.for("openbase.drag");
  const old = window[k];
  if (old) old.stop();
  const s = {started: false, dropped: false};
  const start = () => { s.started = true; };
  const drop = () => { s.dropped = true; };
  addEventListener("dragstart", start, true);
  addEventListener("drop", drop, true);
  s.stop = () => { removeEventListener("dragstart", start, true); removeEventListener("drop", drop, true); };
  Object.defineProperty(window, k, {value: s, configurable: true});
}`

// dragStateJS reads and stops the watch: [started, dropped].
// It runs on the source element, so it reads the watch of the frame that
// armed it.
const dragStateJS = `function() { const s = window[Symbol.for("openbase.drag")]; if (!s) throw new Error("no drag watch in this frame"); s.stop(); return [s.started, s.dropped]; }`

// dragDropJS is the HTML5 drag-and-drop a page gets when the mouse
// sequence started a native drag that no drop ended (Chromium runs no OS
// drag loop under automation): dragstart on the source, dragenter and
// dragover on the drop target, then drop and dragend, sharing one
// DataTransfer. this is the source; target is the drop element or null for
// the element at (x1, y1).
const dragDropJS = `function(target, x0, y0, x1, y1) {
  const dt = new DataTransfer();
  const to = target || document.elementFromPoint(x1, y1);
  if (!to) return "no element at the drop point";
  const fire = (el, type, x, y) => el.dispatchEvent(new DragEvent(type, {bubbles: true, cancelable: true, composed: true, dataTransfer: dt, clientX: x, clientY: y}));
  if (!fire(this, "dragstart", x0, y0)) return "the page cancelled the drag";
  fire(this, "drag", x0, y0);
  fire(to, "dragenter", x1, y1);
  const over = fire(to, "dragover", x1, y1);
  if (!over) fire(to, "drop", x1, y1); else fire(this, "dragleave", x1, y1);
  fire(this, "dragend", x1, y1);
  return over ? "the drop target did not accept the drop (no dragover handler called preventDefault)" : "";
}`

// Drag presses the mouse on source, moves it in steps to the target's
// center (or by DX, DY) and releases it there: what mouse-event drag
// libraries, sliders and canvases see. When that starts an HTML5 drag that
// no drop ends, it also dispatches the HTML5 drag-and-drop events. It
// returns how the drop was made.
func (b *Browser) Drag(ctx context.Context, tabID string, source Target, o DragOptions) (string, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return "", err
	}
	toElement := o.Target.Ref != "" || o.Target.Selector != ""
	if !toElement && o.DX == 0 && o.DY == 0 {
		return "", errors.New("give a drop target (ref or selector) or dx and dy")
	}
	var targetID int64
	if toElement {
		// Into view first, so the source scrolled into view after it stays
		// close: both are usually on screen together.
		if targetID, _, _, err = b.point(ctx, tab, o.Target); err != nil {
			return "", err
		}
	}
	sourceID, x0, y0, err := b.point(ctx, tab, source)
	if err != nil {
		return "", err
	}
	targetAt := func() (float64, float64, error) {
		x, y, ok, err := b.center(ctx, tab, targetID)
		if err != nil {
			return 0, 0, staleError(o.Target, err)
		}
		if !ok {
			return 0, 0, fmt.Errorf("element %s is not visible (hidden, collapsed or zero-size)", o.Target)
		}
		return x, y, nil
	}
	x1, y1 := x0+o.DX, y0+o.DY
	if toElement {
		if x1, y1, err = targetAt(); err != nil {
			return "", err
		}
	}
	steps := o.Steps
	if steps <= 0 {
		steps = 12
	}
	steps = min(steps, 100)
	var vw, vh float64
	if toElement {
		var m layoutMetrics
		if err := b.call(ctx, tab, "Page.getLayoutMetrics", nil, &m); err != nil {
			return "", err
		}
		vw, vh = m.CSSLayoutViewport.ClientWidth, m.CSSLayoutViewport.ClientHeight
	}
	offScreen := func(x, y float64) bool { return x < 0 || y < 0 || x >= vw || y >= vh }
	armed := b.callOn(ctx, tab, sourceID, dragArmJS, nil, nil) == nil
	// No OS drag loop: a native drag the press starts ends at once, and the
	// HTML5 events below stand in for it.
	if b.call(ctx, tab, "Input.setInterceptDrags", map[string]any{"enabled": true}, nil) == nil {
		defer b.c.send(tab.session, "Input.setInterceptDrags", map[string]any{"enabled": false})
	}
	held := map[string]any{"button": "left", "buttons": 1}
	move := func(fromX, fromY, toX, toY float64, n int) error {
		for i := 1; i <= n; i++ {
			f := float64(i) / float64(n)
			if err := b.mouse(ctx, tab, "mouseMoved", fromX+(toX-fromX)*f, fromY+(toY-fromY)*f, held); err != nil {
				return err
			}
			time.Sleep(16 * time.Millisecond)
		}
		return nil
	}
	if err := b.mouse(ctx, tab, "mouseMoved", x0, y0, nil); err != nil {
		return "", err
	}
	if err := b.mouse(ctx, tab, "mousePressed", x0, y0, map[string]any{"button": "left", "buttons": 1, "clickCount": 1}); err != nil {
		return "", err
	}
	mx, my := x0, y0
	if toElement && offScreen(x1, y1) {
		// The target is out of view once the source is in it: carry the
		// source toward it with the wheel held down, as a person does, until
		// the target scrolls into view.
		ex, ey := min(max(x1, 2), vw-2), min(max(y1, 2), vh-2)
		if err := move(mx, my, ex, ey, max(steps/2, 1)); err != nil {
			return "", err
		}
		mx, my = ex, ey
		for range 40 {
			if !offScreen(x1, y1) {
				break
			}
			dx, dy := 0.0, 0.0
			if x1 < 0 || x1 >= vw {
				dx = min(max(x1-vw/2, -vh), vh)
			}
			if y1 < 0 || y1 >= vh {
				dy = min(max(y1-vh/2, -vh), vh)
			}
			if err := b.mouse(ctx, tab, "mouseWheel", mx, my, map[string]any{"button": "left", "buttons": 1, "deltaX": dx, "deltaY": dy}); err != nil {
				return "", err
			}
			time.Sleep(120 * time.Millisecond)
			if err := b.mouse(ctx, tab, "mouseMoved", mx, my, held); err != nil {
				return "", err
			}
			nx, ny, err := targetAt()
			if err != nil {
				return "", err
			}
			if nx == x1 && ny == y1 {
				break // nothing scrolls any further
			}
			x1, y1 = nx, ny
		}
		if offScreen(x1, y1) {
			_ = b.mouse(ctx, tab, "mouseReleased", mx, my, map[string]any{"button": "left", "buttons": 0, "clickCount": 1})
			return "", fmt.Errorf("drag of %s: target %s stayed out of view while dragging (scrolling with the mouse held did not bring it in), so nothing was dropped on it; scroll so both are on screen, or drag in steps with dx/dy", source, o.Target)
		}
	}
	if err := move(mx, my, x1, y1, steps); err != nil {
		return "", err
	}
	if err := b.mouse(ctx, tab, "mouseReleased", x1, y1, map[string]any{"button": "left", "buttons": 0, "clickCount": 1}); err != nil {
		return "", err
	}
	done := fmt.Sprintf("dragged %s to (%.0f, %.0f)", source, x1, y1)
	if toElement {
		done = fmt.Sprintf("dragged %s onto %s", source, o.Target)
	}
	if !armed {
		return done + "; the page's drag events could not be watched, so the drop is unconfirmed: check the page", nil
	}
	time.Sleep(50 * time.Millisecond)
	// The watch lives in the source's frame (it may be an iframe).
	var state [2]bool
	if err := b.callOn(ctx, tab, sourceID, dragStateJS, nil, &state); err != nil {
		return done + "; the drop is unconfirmed (the source's drag events could not be read: " + err.Error() + "): check the page", nil
	}
	if !state[0] || state[1] {
		return done, nil
	}
	// A native drag started and nothing dropped: the HTML5 events.
	var target any
	if toElement {
		var res struct {
			Object remoteObject `json:"object"`
		}
		if err := b.call(ctx, tab, "DOM.resolveNode", map[string]any{"backendNodeId": targetID}, &res); err != nil {
			return "", staleError(o.Target, err)
		}
		defer b.releaseObject(tab, res.Object.ObjectID)
		target = res.Object.ObjectID
	}
	var problem string
	if err := b.callOnObjects(ctx, tab, sourceID, dragDropJS, target, []any{x0, y0, x1, y1}, &problem); err != nil {
		return "", err
	}
	if problem != "" {
		return "", fmt.Errorf("drag of %s: %s", source, problem)
	}
	return done + " (HTML5 drag and drop)", nil
}

// callOnObjects is callOn whose first argument is a remote object (an
// object ID, or nil for null), followed by plain values.
func (b *Browser) callOnObjects(ctx context.Context, tab *Tab, backend int64, fn string, object any, args []any, out any) error {
	var res struct {
		Object remoteObject `json:"object"`
	}
	if err := b.call(ctx, tab, "DOM.resolveNode", map[string]any{"backendNodeId": backend}, &res); err != nil {
		return err
	}
	defer b.releaseObject(tab, res.Object.ObjectID)
	first := map[string]any{"value": nil}
	if id, ok := object.(string); ok && id != "" {
		first = map[string]any{"objectId": id}
	}
	callArgs := []map[string]any{first}
	for _, a := range args {
		callArgs = append(callArgs, map[string]any{"value": a})
	}
	var r struct {
		Result           remoteObject `json:"result"`
		ExceptionDetails *struct {
			Text      string       `json:"text"`
			Exception remoteObject `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := b.call(ctx, tab, "Runtime.callFunctionOn", map[string]any{"objectId": res.Object.ObjectID, "functionDeclaration": fn,
		"arguments": callArgs, "returnByValue": true, "awaitPromise": true}, &r); err != nil {
		return err
	}
	if r.ExceptionDetails != nil {
		return errors.New(r.ExceptionDetails.Exception.Description + r.ExceptionDetails.Text)
	}
	if out != nil && len(r.Result.Value) > 0 {
		return json.Unmarshal(r.Result.Value, out)
	}
	return nil
}

// Hover moves the mouse over an element.
func (b *Browser) Hover(ctx context.Context, tabID string, t Target) error {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return err
	}
	defer b.release(tab)
	return b.retry(ctx, tab, t, func(t Target) error {
		_, x, y, err := b.point(ctx, tab, t)
		if err != nil {
			return err
		}
		return b.moveTo(ctx, tab, x, y)
	})
}

// focus scrolls an element into view and focuses it. A hidden element is
// scrolled to the middle and tried again; if it stays hidden the error names
// the control that likely shows it.
func (b *Browser) focus(ctx context.Context, tab *Tab, t Target) (int64, error) {
	deadline := t.deadline()
	id, err := b.nodeBy(ctx, tab, t, deadline)
	if err != nil {
		return 0, err
	}
	err = b.focusNode(ctx, tab, id, t)
	if err == nil || !isHidden(err) {
		return id, err
	}
	b.scrollCenter(ctx, tab, id)
	for {
		if err = b.focusNode(ctx, tab, id, t); err == nil {
			return id, nil
		}
		if !isHidden(err) {
			return 0, err
		}
		if !sleepUntil(ctx, deadline) {
			return 0, b.hiddenError(ctx, tab, id, t)
		}
	}
}

const shownJS = `function() { const r = this.getBoundingClientRect(); return r.width > 0 && r.height > 0 && getComputedStyle(this).visibility !== "hidden"; }`

func (b *Browser) focusNode(ctx context.Context, tab *Tab, id int64, t Target) error {
	if err := b.call(ctx, tab, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": id}, nil); err != nil {
		return staleError(t, err)
	}
	if err := b.call(ctx, tab, "DOM.focus", map[string]any{"backendNodeId": id}, nil); err != nil {
		if strings.Contains(err.Error(), "not focusable") {
			var shown bool
			if b.callOn(ctx, tab, id, shownJS, nil, &shown) == nil && !shown {
				return &HiddenError{Target: t}
			}
			return fmt.Errorf("element %s cannot take text input (not focusable); snapshot to find the input", t)
		}
		return staleError(t, err)
	}
	return nil
}

// maskedFieldJS reports whether an element (this) takes a secret: a password
// input, a one-time code or card field, or a name that says so.
const maskedFieldJS = `function() {
  const e = this;
  // Tag checks, not instanceof: an element in a frame has its frame's classes.
  if (!e || e.nodeType !== 1) return false;
  if (e.tagName === "INPUT" && e.type === "password") return true;
  const attr = n => (e.getAttribute(n) || "").toLowerCase();
  if (/password|one-time-code|cc-number|cc-csc|cc-exp/.test(attr("autocomplete"))) return true;
  const names = [attr("name"), e.id.toLowerCase(), attr("aria-label"), attr("placeholder")].join(" ");
  return /pass|pwd|secret|token|otp|cvv|cvc|card.?number|api.?key|(^|[^a-z])pin([^a-z]|$)/.test(names);
}`

// Secret reports whether text typed into the target (or, with no target, the
// focused element) should be kept out of logs and run records. A target that
// cannot be checked counts as secret.
func (b *Browser) Secret(ctx context.Context, tabID string, t Target) bool {
	tab, err := b.tab(tabID)
	if err != nil {
		return true
	}
	var secret bool
	if t.Ref == "" && t.Selector == "" {
		err = b.eval(ctx, tab, "("+maskedFieldJS+").call(document.activeElement)", &secret)
	} else {
		var id int64
		if id, err = b.node(ctx, tab, t); err == nil {
			err = b.callOn(ctx, tab, id, maskedFieldJS, nil, &secret)
		}
	}
	return err != nil || secret
}

// Type types text into an element at the caret, optionally pressing Enter.
func (b *Browser) Type(ctx context.Context, tabID string, t Target, text string, submit bool) error {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return err
	}
	defer b.release(tab)
	b.expectHandler(tab)
	b.expectInput(tab)
	if t.Ref != "" || t.Selector != "" {
		if err := b.retry(ctx, tab, t, func(t Target) error { _, err := b.focus(ctx, tab, t); return err }); err != nil {
			return err
		}
	}
	if text != "" {
		if err := b.insert(ctx, tab, text); err != nil {
			return err
		}
	}
	if submit {
		return b.press(ctx, tab, "Enter")
	}
	return nil
}

const selectAllJS = `function() {
  if (this.tagName === "INPUT" && ["checkbox","radio","file","submit","button","image","reset","color"].includes(this.type))
    return "fill does not work on <input type=" + this.type + ">; use " + (this.type === "file" ? "upload_file" : "click");
  if (this.tagName === "SELECT") return "fill does not work on <select>; use select_option";
  if (typeof this.select === "function") { try { this.select(); } catch (e) {} }
  else if (this.isContentEditable) { const r = document.createRange(); r.selectNodeContents(this); const s = getSelection(); s.removeAllRanges(); s.addRange(r); }
  return "";
}`

// setRangeJS sets a slider (<input type=range>) as dragging it would: typed
// text does nothing there. The browser moves the value to the nearest one
// the slider allows. It returns null for any other element.
const setRangeJS = `function(v) {
  if (this.tagName !== "INPUT" || this.type !== "range") return null;
  if (this.disabled) return {error: "the slider is disabled"};
  if (v.trim() === "" || !Number.isFinite(Number(v))) return {error: "a slider takes a number, not " + JSON.stringify(v)};
  const was = this.value;
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(this, v.trim());
  if (this.value !== was) {
    this.dispatchEvent(new Event("input", {bubbles: true}));
    this.dispatchEvent(new Event("change", {bubbles: true}));
  }
  if (Number(this.value) !== Number(v))
    return {error: "the slider is at " + this.value + ", not " + v.trim() + ": it goes from " + (this.min || "0") + " to " + (this.max || "100") + " in steps of " + (this.step || "1")};
  return {};
}`

const setValueJS = `function(v) {
  if (!("value" in this)) return false;
  if (this.value === v) return true;
  const proto = Object.getPrototypeOf(this);
  const d = Object.getOwnPropertyDescriptor(proto, "value");
  if (d && d.set) d.set.call(this, v); else this.value = v;
  this.dispatchEvent(new Event("input", {bubbles: true}));
  this.dispatchEvent(new Event("change", {bubbles: true}));
  return this.value === v;
}`

// Fill replaces an input's value, firing the events a person's typing would,
// or sets a slider.
func (b *Browser) Fill(ctx context.Context, tabID string, t Target, value string) error {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return err
	}
	defer b.release(tab)
	b.expectInput(tab)
	return b.retry(ctx, tab, t, func(t Target) error { return b.fill(ctx, tab, t, value) })
}

func (b *Browser) fill(ctx context.Context, tab *Tab, t Target, value string) error {
	id, err := b.focus(ctx, tab, t)
	if err != nil {
		return err
	}
	var slider *struct {
		Error string `json:"error"`
	}
	if err := b.callOn(ctx, tab, id, setRangeJS, []any{value}, &slider); err != nil {
		return staleError(t, err)
	}
	if slider != nil {
		if slider.Error != "" {
			return errors.New(slider.Error)
		}
		return nil
	}
	var refusal string
	if err := b.callOn(ctx, tab, id, selectAllJS, nil, &refusal); err != nil {
		return staleError(t, err)
	}
	if refusal != "" {
		return errors.New(refusal)
	}
	if value == "" {
		if err := b.press(ctx, tab, "Delete"); err != nil {
			return err
		}
	} else if err := b.insert(ctx, tab, value); err != nil {
		return err
	}
	// Date, time and some masked inputs ignore typed text; set them directly.
	var ok bool
	if err := b.callOn(ctx, tab, id, setValueJS, []any{value}, &ok); err != nil {
		return staleError(t, err)
	}
	return nil
}

// selectJS picks options of a <select>: this, the control of a <label>, or
// the one <select> inside a wrapper.
const selectJS = `function(want) {
  let s = this;
  if (s.tagName === "LABEL" && s.control) s = s.control;
  if (s.tagName !== "SELECT") { const inner = s.querySelectorAll ? s.querySelectorAll("select") : []; if (inner.length === 1) s = inner[0]; }
  if (s.tagName !== "SELECT") return {error: "not a <select> element; click the option instead"};
  const picked = [];
  for (const o of s.options) {
    const hit = want.includes(o.value) || want.includes(o.label) || want.includes(o.text.trim());
    if (hit && (s.multiple || picked.length === 0)) { picked.push(o.label || o.value); o.selected = true; }
    else if (s.multiple) o.selected = false;
  }
  if (!picked.length) return {error: "no option matches " + JSON.stringify(want) + "; options: " + JSON.stringify([...s.options].slice(0, 30).map(o => o.label || o.value))};
  s.dispatchEvent(new Event("input", {bubbles: true}));
  s.dispatchEvent(new Event("change", {bubbles: true}));
  return {picked};
}`

// Select picks options of a <select> by value or label.
func (b *Browser) Select(ctx context.Context, tabID string, t Target, values []string) ([]string, error) {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return nil, err
	}
	defer b.release(tab)
	b.expectHandler(tab)
	var picked []string
	err = b.retry(ctx, tab, t, func(t Target) error {
		var err error
		picked, err = b.selectOptions(ctx, tab, t, values)
		return err
	})
	return picked, err
}

func (b *Browser) selectOptions(ctx context.Context, tab *Tab, t Target, values []string) ([]string, error) {
	id, err := b.node(ctx, tab, t)
	if err != nil {
		return nil, err
	}
	var r struct {
		Error  string   `json:"error"`
		Picked []string `json:"picked"`
	}
	if err := b.callOn(ctx, tab, id, selectJS, []any{values}, &r); err != nil {
		return nil, staleError(t, err)
	}
	if strings.HasPrefix(r.Error, "not a <select>") {
		// A custom dropdown: open it and click the matching option.
		if picked, ok, err := b.selectARIA(ctx, tab, id, t, values); ok {
			return picked, err
		}
		return nil, fmt.Errorf("element %s is not a <select> or a dropdown (role=combobox or listbox); click it, then click the option", t)
	}
	if r.Error != "" {
		return nil, errors.New(r.Error)
	}
	return r.Picked, nil
}

// Press presses a key or chord such as Enter, Tab, ArrowDown or Control+A,
// in the focused element or in target after focusing it.
func (b *Browser) Press(ctx context.Context, tabID string, t Target, key string) error {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return err
	}
	defer b.release(tab)
	if t.Ref != "" || t.Selector != "" {
		if err := b.retry(ctx, tab, t, func(t Target) error { _, err := b.focus(ctx, tab, t); return err }); err != nil {
			return err
		}
	}
	return b.press(ctx, tab, key)
}

func (b *Browser) press(ctx context.Context, tab *Tab, chord string) error {
	k, err := parseKey(chord)
	if err != nil {
		return err
	}
	down := map[string]any{"type": "keyDown", "key": k.key, "code": k.code, "windowsVirtualKeyCode": k.keyCode, "modifiers": k.modifiers}
	if k.text != "" {
		down["text"] = k.text
	} else {
		down["type"] = "rawKeyDown"
	}
	if k.commands != nil {
		down["commands"] = k.commands
	}
	if err := b.call(ctx, tab, "Input.dispatchKeyEvent", down, nil); err != nil {
		return err
	}
	return b.call(ctx, tab, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": k.key, "code": k.code,
		"windowsVirtualKeyCode": k.keyCode, "modifiers": k.modifiers}, nil)
}

// Scroll scrolls an element into view, or the page (or the element under
// target) by dx, dy CSS pixels.
func (b *Browser) Scroll(ctx context.Context, tabID string, t Target, dx, dy float64) (string, error) {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return "", err
	}
	defer b.release(tab)
	x, y := -1.0, -1.0
	if t.Ref != "" || t.Selector != "" {
		if err := b.retry(ctx, tab, t, func(t Target) error {
			var err error
			_, x, y, err = b.point(ctx, tab, t)
			return err
		}); err != nil {
			return "", err
		}
	}
	if dx != 0 || dy != 0 {
		if x < 0 {
			var m layoutMetrics
			if err := b.call(ctx, tab, "Page.getLayoutMetrics", nil, &m); err != nil {
				return "", err
			}
			x, y = m.CSSLayoutViewport.ClientWidth/2, m.CSSLayoutViewport.ClientHeight/2
		}
		if err := b.wheel(ctx, tab, x, y, dx, dy); err != nil {
			return "", err
		}
		time.Sleep(150 * time.Millisecond)
	}
	var pos struct{ X, Y, H, VH float64 }
	if err := b.eval(ctx, tab, "({X: scrollX, Y: scrollY, H: document.documentElement.scrollHeight, VH: innerHeight})", &pos); err != nil {
		return "", err
	}
	return fmt.Sprintf("scroll position %.0f,%.0f of page height %.0f (viewport %.0f)", pos.X, pos.Y, pos.H, pos.VH), nil
}

type layoutMetrics struct {
	CSSLayoutViewport struct {
		ClientWidth  float64 `json:"clientWidth"`
		ClientHeight float64 `json:"clientHeight"`
		PageX        float64 `json:"pageX"`
		PageY        float64 `json:"pageY"`
	} `json:"cssLayoutViewport"`
	CSSContentSize struct {
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	} `json:"cssContentSize"`
}

// EvalError is an exception thrown by page JavaScript.
type EvalError struct{ Message string }

func (e *EvalError) Error() string { return "the script threw: " + e.Message }

// eval evaluates an expression in the page and decodes its JSON value.
func (b *Browser) eval(ctx context.Context, tab *Tab, expr string, out any) error {
	var r struct {
		Result           remoteObject `json:"result"`
		ExceptionDetails *struct {
			Text      string       `json:"text"`
			Exception remoteObject `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := b.call(ctx, tab, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true, "userGesture": true}, &r); err != nil {
		return err
	}
	if r.ExceptionDetails != nil {
		msg := r.ExceptionDetails.Exception.Description
		if msg == "" {
			msg = r.ExceptionDetails.Text
		}
		return &EvalError{msg}
	}
	if out != nil {
		if len(r.Result.Value) == 0 {
			return json.Unmarshal([]byte("null"), out)
		}
		return json.Unmarshal(r.Result.Value, out)
	}
	return nil
}

// Evaluate runs an expression (awaiting promises) and returns its JSON value.
func (b *Browser) Evaluate(ctx context.Context, tabID, expr string) (json.RawMessage, error) {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return nil, err
	}
	defer b.release(tab)
	var v json.RawMessage
	err = b.eval(ctx, tab, expr, &v)
	return v, err
}

// Navigate loads url (or goes back, forward or reloads) and waits for load.
func (b *Browser) Navigate(ctx context.Context, tabID, url string, timeout time.Duration) (string, error) {
	// Other calls on this tab wait until the new page has loaded.
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return "", err
	}
	defer b.release(tab)
	switch url {
	case "back", "forward":
		var h struct {
			CurrentIndex int `json:"currentIndex"`
			Entries      []struct {
				ID int `json:"id"`
			} `json:"entries"`
		}
		if err := b.call(ctx, tab, "Page.getNavigationHistory", nil, &h); err != nil {
			return "", err
		}
		i := h.CurrentIndex - 1
		if url == "forward" {
			i = h.CurrentIndex + 1
		}
		if i < 0 || i >= len(h.Entries) {
			return "", fmt.Errorf("there is no page to go %s to", url)
		}
		if err := b.call(ctx, tab, "Page.navigateToHistoryEntry", map[string]any{"entryId": h.Entries[i].ID}, nil); err != nil {
			return "", err
		}
	case "reload":
		if err := b.call(ctx, tab, "Page.reload", nil, nil); err != nil {
			return "", err
		}
	default:
		var r struct {
			ErrorText string `json:"errorText"`
		}
		if err := b.call(ctx, tab, "Page.navigate", map[string]any{"url": url}, &r); err != nil {
			return "", err
		}
		if answered := httpAnswered[r.ErrorText]; answered != "" {
			// The site did answer, with an error status and no page:
			// Chromium shows its own error page. The tools judge the
			// document's status like any other load.
			time.Sleep(50 * time.Millisecond)
			load, err := b.waitLoad(ctx, tab, timeout)
			return withLoad(answered+" ("+r.ErrorText+")", load), err
		}
		if r.ErrorText != "" {
			hint := ""
			if strings.Contains(url, "localhost") || strings.Contains(url, "127.0.0.1") {
				hint = TunnelHint
			}
			return "", fmt.Errorf("navigation to %s failed: %s%s", url, r.ErrorText, hint)
		}
	}
	time.Sleep(50 * time.Millisecond)
	return b.waitLoad(ctx, tab, timeout)
}

// TunnelHint follows a failed load of a localhost URL. It is true of a
// server's browser only: one on this machine reaches its localhost, so local
// mode and openbase b take the hint out.
const TunnelHint = " (localhost is the browser's own machine: run `openbase tunnel <port>` on yours and attach it with tunnel_attach)"

// httpAnswered are the navigation errors Chromium reports for an HTTP
// response it would not render: the server answered, so the load has a
// status to judge.
var httpAnswered = map[string]string{
	"net::ERR_HTTP_RESPONSE_CODE_FAILURE": "the site answered with an error status and an empty page",
	"net::ERR_INVALID_AUTH_CREDENTIALS":   "the site asked for HTTP authentication",
}

func withLoad(note, load string) string {
	if load == "" {
		return note
	}
	return note + "; " + load
}

// waitLoad waits for the document to finish loading. A page still loading at
// the deadline is a note, not an error; a renderer that dies meanwhile ends
// the wait with ErrCrashed.
func (b *Browser) waitLoad(ctx context.Context, tab *Tab, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	deadline := time.Now().Add(timeout)
	backoff := 20 * time.Millisecond
	for {
		b.mu.Lock()
		if tab.loaded == nil {
			tab.loaded = make(chan struct{})
		}
		loaded := tab.loaded
		dead := tab.dead
		b.mu.Unlock()

		var state string
		err := b.eval(ctx, tab, "document.readyState", &state)
		if err == nil && state == "complete" {
			return "", nil
		}
		if errors.Is(err, ErrCrashed) {
			b.mu.Lock()
			reason := tab.crashed
			b.mu.Unlock()
			if reason != "" {
				reason = " (" + reason + ")"
			}
			return "", fmt.Errorf("%w: the page in tab %s crashed while loading%s; the next call reloads it", ErrCrashed, tab.ID, reason)
		}
		var dialog *DialogError
		if errors.As(err, &dialog) {
			return "note: " + dialog.Error(), nil
		}
		rem := time.Until(deadline)
		if rem <= 0 || ctx.Err() != nil {
			return fmt.Sprintf("note: the page was still loading after %s", timeout), nil
		}
		wait := min(backoff, rem)
		t := time.NewTimer(wait)
		select {
		case <-loaded:
			t.Stop()
		case <-dead:
			t.Stop()
		case <-ctx.Done():
			t.Stop()
			return fmt.Sprintf("note: the page was still loading after %s", timeout), nil
		case <-t.C:
			backoff = min(backoff*2, 100*time.Millisecond)
		}
	}
}

// Settle waits for an action's effects: if it started a navigation, until
// the new page loads (at most timeout); otherwise until the page's DOM stops
// changing (settleQuiet without a mutation, at most settleCap). An action
// that changes nothing returns in about settleQuiet (settleFirst after a
// click, a key press or a select, whose handler may change the page from a
// timer), where a fixed sleep cost every action its whole length. Fetches the action started are waited
// for by the change report (quiet), which knows which ones are new.
func (b *Browser) Settle(ctx context.Context, tabID string, navsBefore int, timeout time.Duration) string {
	tab, err := b.tab(tabID)
	if err != nil {
		return ""
	}
	navigated := func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return tab.navs != navsBefore
	}
	b.mu.Lock()
	tab.actedAt = time.Now()
	handler, typed := tab.handler, tab.typed
	tab.handler, tab.typed, tab.search = false, false, false
	b.mu.Unlock()
	// A navigation that starts after Settle returns is the change report's
	// to wait for (Changes).
	defer func() {
		b.mu.Lock()
		tab.settledNavs, tab.settled = tab.navs, true
		b.mu.Unlock()
	}()
	if !navigated() {
		first := time.Duration(0)
		if handler {
			first = settleFirst
		}
		if search := b.domQuiet(ctx, tab, first); search && typed {
			b.mu.Lock()
			tab.search = true
			b.mu.Unlock()
		}
	}
	if !navigated() {
		return ""
	}
	// Until the new document commits, the old one reads as loaded: wait
	// for the navigation to stop, as long as its document request is in
	// flight (a slow server) or for a moment (a navigation that turns into
	// a download or a 204 may never stop loading).
	b.committed(ctx, tab, timeout)
	note, err := b.waitLoad(ctx, tab, timeout)
	if err != nil {
		return "note: the page crashed while loading; the next call reloads it"
	}
	return note
}

// committed waits, at most timeout, while the tab's main frame is loading a
// navigation whose document request is pending, or for navGrace.
func (b *Browser) committed(ctx context.Context, tab *Tab, timeout time.Duration) {
	start := time.Now()
	for {
		b.mu.Lock()
		loading := tab.loading
		pending := false
		if tab.doc != nil {
			for _, r := range b.pending {
				if r == tab.doc {
					pending = true
					break
				}
			}
		}
		b.mu.Unlock()
		waited := time.Since(start)
		if !loading || waited >= timeout || (!pending && waited >= navGrace) || ctx.Err() != nil {
			return
		}
		t := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
		case <-tab.dead:
		case <-t.C:
		}
		t.Stop()
	}
}

// navGrace is how long Settle waits for a navigation to commit while no
// document request is in flight.
const navGrace = 500 * time.Millisecond

// How Settle decides that an action's effects are done.
const (
	// settleQuiet is how long the DOM must go without a change.
	settleQuiet = 30 * time.Millisecond
	// settleCap is the most Settle waits for the DOM to go quiet, about
	// what a fixed sleep used to cost every action.
	settleCap = 150 * time.Millisecond
	// settleFirst is how long Settle waits for a first change after an
	// action that usually runs a page handler: handlers often update the
	// page, or navigate, from a short timer (a checkbox that filters a list
	// after 100 ms, a link that waits for an analytics beacon). The
	// checkbox's own state is not a DOM mutation, so without this wait the
	// report would show the box and miss the list. It is the fixed wait
	// every action used to make, so such a handler is not missed now where
	// it was caught before.
	settleFirst = 150 * time.Millisecond
)

// settleJS resolves once the document has gone %d ms without a mutation
// (and, before any mutation, %d ms have passed), or after %d ms, to whether
// the focused element is a search box (searchGrace). It runs in an isolated
// world, out of the page scripts' sight.
const settleJS = `new Promise((done) => {
  const quiet = %d, first = %d, cap = %d, t0 = performance.now();
  let last = t0, seen = false;
  const o = new MutationObserver(() => { last = performance.now(); seen = true; });
  o.observe(document, { subtree: true, childList: true, attributes: true, characterData: true });
  const search = () => {
    const a = document.activeElement;
    if (!a || a === document.body) return false;
    const role = (a.getAttribute("role") || "").toLowerCase();
    return a.type === "search" || role === "searchbox" || role === "combobox" || a.hasAttribute("aria-autocomplete") ||
      a.hasAttribute("list") || !!a.closest("[role=search], search");
  };
  const tick = () => {
    const now = performance.now();
    if ((now - last >= quiet && (seen || now - t0 >= first)) || now - t0 >= cap) { o.disconnect(); done(search()); return; }
    setTimeout(tick, 5);
  };
  setTimeout(tick, quiet);
})`

// domQuiet waits, at most settleCap, for the tab's DOM to stop changing,
// and reports whether the focused element is then a search box. A
// navigation, a dialog or a crash ends the wait early; so does a page that
// throttles timers (a background tab), by the deadline here.
func (b *Browser) domQuiet(ctx context.Context, tab *Tab, first time.Duration) (search bool) {
	ctx, cancel := context.WithTimeout(ctx, settleCap+50*time.Millisecond)
	defer cancel()
	world, err := b.settleWorld(ctx, tab)
	if err != nil {
		return false
	}
	expr := fmt.Sprintf(settleJS, settleQuiet.Milliseconds(), first.Milliseconds(), settleCap.Milliseconds())
	var res struct {
		Result struct {
			Value bool `json:"value"`
		} `json:"result"`
	}
	err = b.call(ctx, tab, "Runtime.evaluate", map[string]any{"expression": expr, "contextId": world, "awaitPromise": true, "returnByValue": true}, &res)
	if err != nil && ctx.Err() == nil {
		// The world went with its document (or was never there): forget it.
		b.mu.Lock()
		tab.settleCtx = 0
		b.mu.Unlock()
	}
	return err == nil && res.Result.Value
}

// settleWorld is the isolated world domQuiet runs in, made once per
// document of the tab's main frame.
func (b *Browser) settleWorld(ctx context.Context, tab *Tab) (int, error) {
	b.mu.Lock()
	id, doc, docs := tab.settleCtx, tab.settleDoc, tab.docs
	b.mu.Unlock()
	if id != 0 && doc == docs {
		return id, nil
	}
	var world struct {
		ID int `json:"executionContextId"`
	}
	if err := b.call(ctx, tab, "Page.createIsolatedWorld", map[string]any{"frameId": tab.TargetID, "worldName": "openbase-settle"}, &world); err != nil {
		return 0, err
	}
	b.mu.Lock()
	tab.settleCtx, tab.settleDoc = world.ID, docs
	b.mu.Unlock()
	return world.ID, nil
}

// Navs returns a tab's main-frame navigation counter, for Settle.
func (b *Browser) Navs(tabID string) int {
	tab, err := b.tab(tabID)
	if err != nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return tab.navs
}

// Page describes a tab: ID, title and URL, and any open dialog. The title
// and URL are read from the document, since target events can lag behind a
// load; with a dialog open (which blocks scripts) the last known ones are used.
func (b *Browser) Page(ctx context.Context, tabID string) (id, title, url string, dialog *Dialog) {
	tab, err := b.tab(tabID)
	if err != nil {
		return "", "", "", nil
	}
	b.mu.Lock()
	open := tab.dialog != nil
	b.mu.Unlock()
	if !open {
		ectx, cancel := context.WithTimeout(ctx, 2*time.Second)
		var doc [2]string
		if b.eval(ectx, tab, "[document.title, location.href]", &doc) == nil {
			b.mu.Lock()
			tab.Title, tab.URL = doc[0], doc[1]
			b.mu.Unlock()
		}
		cancel()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return tab.ID, tab.Title, tab.URL, tab.dialog
}

// Where is the tab's title and URL as last read, without reading the page.
func (b *Browser) Where(tabID string) (title, url string) {
	tab, err := b.tab(tabID)
	if err != nil {
		return "", ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return tab.Title, tab.URL
}

// HandleDialog accepts or dismisses the open JavaScript dialog.
func (b *Browser) HandleDialog(ctx context.Context, tabID string, accept bool, prompt string) error {
	tab, err := b.tab(tabID)
	if err != nil {
		return err
	}
	b.mu.Lock()
	open := tab.dialog != nil
	b.mu.Unlock()
	if !open {
		return errors.New("no dialog is open in this tab")
	}
	p := map[string]any{"accept": accept}
	if prompt != "" {
		p["promptText"] = prompt
	}
	if err := b.call(ctx, tab, "Page.handleJavaScriptDialog", p, nil); err != nil {
		return err
	}
	b.mu.Lock()
	tab.dialog = nil
	b.mu.Unlock()
	return nil
}

// hideOverlaysJS hides, for an element capture, the fixed and sticky
// elements drawn over the element (this): a site's sticky header or a
// floating button would cover it in the image. Its ancestors and
// descendants stay. When the element reaches past the viewport the capture
// grows the viewport, which moves fixed elements, so any fixed element
// across its width is hidden. restoreOverlaysJS puts them back.
const hideOverlaysJS = `function() {
  const r = this.getBoundingClientRect();
  const tall = r.top < 0 || r.bottom > innerHeight;
  const hidden = [];
  for (const e of document.querySelectorAll("body *")) {
    if (e === this || e.contains(this) || this.contains(e)) continue;
    const pos = getComputedStyle(e).position;
    if (pos !== "fixed" && pos !== "sticky") continue;
    const o = e.getBoundingClientRect();
    if (o.width < 1 || o.height < 1 || o.right <= r.left || o.left >= r.right) continue;
    if ((o.bottom <= r.top || o.top >= r.bottom) && !(tall && pos === "fixed")) continue;
    hidden.push([e, e.style.getPropertyValue("visibility"), e.style.getPropertyPriority("visibility")]);
  }
  for (const [e] of hidden) e.style.setProperty("visibility", "hidden", "important");
  const k = Symbol.for("openbase.overlays");
  window[k] = (window[k] || []).concat(hidden);
  return hidden.length;
}`

const restoreOverlaysJS = `(() => {
  const k = Symbol.for("openbase.overlays");
  for (const [e, v, p] of window[k] || []) { if (v) e.style.setProperty("visibility", v, p); else e.style.removeProperty("visibility"); }
  delete window[k];
})()`

// PaintWait bounds one capture. Chromium answers Page.captureScreenshot
// only once the tab paints a frame, and a tab that never paints (one whose
// navigation became a download, a blank or frozen renderer) never answers;
// the call would hold the tab until the client gave up.
var PaintWait = 20 * time.Second

var errNoPaint = errors.New("no frame painted")

// NoPaintError is a capture of a tab that painted no frame in time.
type NoPaintError struct {
	Tab    string
	Waited time.Duration
}

func (e *NoPaintError) Error() string {
	return fmt.Sprintf("tab %s painted no frame in %s, so there is no image to capture: the page may be blank, busy running script, or a download instead of a page. snapshot or extract read the page without painting; downloads lists a file the tab saved", e.Tab, e.Waited)
}

// ScreenshotOptions shape a capture.
type ScreenshotOptions struct {
	Target   Target
	FullPage bool
	Format   string // png or jpeg
	Quality  int
	// Mask paints the page's form fields over the image. A capture whose
	// fields cannot be measured fails rather than returning them unmasked.
	Mask bool
}

// Screenshot captures the viewport, the full page, or one element.
func (b *Browser) Screenshot(ctx context.Context, tabID string, o ScreenshotOptions) ([]byte, error) {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return nil, err
	}
	defer b.release(tab)
	if o.Target.Ref == "" && o.Target.Selector == "" {
		return b.screenshot(ctx, tab, o)
	}
	var shot []byte
	err = b.retry(ctx, tab, o.Target, func(t Target) error {
		o.Target = t
		var err error
		shot, err = b.screenshot(ctx, tab, o)
		return err
	})
	return shot, err
}

func (b *Browser) screenshot(ctx context.Context, tab *Tab, o ScreenshotOptions) ([]byte, error) {
	format := o.Format
	if format == "" {
		format = "png"
	}
	p := map[string]any{"format": format}
	if format == "jpeg" {
		q := o.Quality
		if q <= 0 || q > 100 {
			q = 75
		}
		p["quality"] = q
	}
	var m layoutMetrics
	var clip *[3]float64 // x, y and width in the document, for a clipped capture
	switch {
	case o.Target.Ref != "" || o.Target.Selector != "":
		id, err := b.node(ctx, tab, o.Target)
		if err != nil {
			return nil, err
		}
		if err := b.call(ctx, tab, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": id}, nil); err != nil {
			return nil, staleError(o.Target, err)
		}
		if err := b.call(ctx, tab, "Page.getLayoutMetrics", nil, &m); err != nil {
			return nil, err
		}
		var box struct {
			Model struct {
				Border []float64 `json:"border"`
			} `json:"model"`
		}
		if err := b.call(ctx, tab, "DOM.getBoxModel", map[string]any{"backendNodeId": id}, &box); err != nil {
			return nil, staleError(o.Target, err)
		}
		q := box.Model.Border
		if len(q) != 8 {
			return nil, fmt.Errorf("element %s has no box", o.Target)
		}
		minX, minY, maxX, maxY := q[0], q[1], q[0], q[1]
		for i := 0; i < 8; i += 2 {
			minX, maxX = min(minX, q[i]), max(maxX, q[i])
			minY, maxY = min(minY, q[i+1]), max(maxY, q[i+1])
		}
		if maxX-minX < 1 || maxY-minY < 1 {
			return nil, fmt.Errorf("element %s is not visible (zero-size)", o.Target)
		}
		clip = &[3]float64{minX + m.CSSLayoutViewport.PageX, minY + m.CSSLayoutViewport.PageY, maxX - minX}
		p["clip"] = map[string]any{"x": clip[0], "y": clip[1], "width": clip[2], "height": maxY - minY, "scale": 1}
		p["captureBeyondViewport"] = true
		var n int
		if err := b.callOn(ctx, tab, id, hideOverlaysJS, nil, &n); err != nil {
			return nil, staleError(o.Target, err)
		}
		if n > 0 {
			defer func() {
				cctx, cancel := cleanup(ctx)
				defer cancel()
				_ = b.eval(cctx, tab, restoreOverlaysJS, nil)
			}()
		}
	case o.FullPage:
		if err := b.call(ctx, tab, "Page.getLayoutMetrics", nil, &m); err != nil {
			return nil, err
		}
		h := min(m.CSSContentSize.Height, 16000)
		clip = &[3]float64{0, 0, m.CSSContentSize.Width}
		p["clip"] = map[string]any{"x": 0, "y": 0, "width": m.CSSContentSize.Width, "height": h, "scale": 1}
		p["captureBeyondViewport"] = true
	}
	var before privacy.Fields
	if o.Mask {
		var err error
		if before, err = b.fields(ctx, tab, clip != nil, true); err != nil {
			return nil, fmt.Errorf("measure form fields to mask: %w", err)
		}
	}
	var r struct {
		Data string `json:"data"`
	}
	cctx, cancel := context.WithTimeoutCause(ctx, PaintWait, errNoPaint)
	tab.shot.Lock()
	err := b.call(cctx, tab, "Page.captureScreenshot", p, &r)
	tab.shot.Unlock()
	cancel()
	if err != nil {
		if ctx.Err() == nil && errors.Is(context.Cause(cctx), errNoPaint) {
			return nil, &NoPaintError{Tab: tab.ID, Waited: PaintWait}
		}
		return nil, err
	}
	img, err := base64.StdEncoding.DecodeString(r.Data)
	if err != nil || !o.Mask {
		return img, err
	}
	after, err := b.fields(ctx, tab, clip != nil, false)
	if err != nil {
		return nil, fmt.Errorf("measure form fields to mask: %w", err)
	}
	if clip == nil {
		return privacy.Mask(img, after.W, privacy.Between(before, after))
	}
	return privacy.Mask(img, clip[2], clipBoxes(before, after, clip[0], clip[1]))
}

// SetFiles sets the files of an <input type=file> to paths inside the session.
func (b *Browser) SetFiles(ctx context.Context, tabID string, t Target, paths []string) error {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return err
	}
	defer b.release(tab)
	return b.retry(ctx, tab, t, func(t Target) error { return b.setFiles(ctx, tab, t, paths) })
}

func (b *Browser) setFiles(ctx context.Context, tab *Tab, t Target, paths []string) error {
	id, err := b.node(ctx, tab, t)
	if err != nil {
		return err
	}
	if err := b.call(ctx, tab, "DOM.setFileInputFiles", map[string]any{"files": paths, "backendNodeId": id}, nil); err != nil {
		if strings.Contains(err.Error(), "Node is not a file input") {
			return fmt.Errorf("element %s is not an <input type=file>", t)
		}
		return staleError(t, err)
	}
	// Chromium accepts a path it cannot read and the page sees a file that
	// fails when read: check each one, and clear the input if any is missing.
	var unreadable []int
	if err := b.callOn(ctx, tab, id, unreadableFilesJS, []any{len(paths)}, &unreadable); err != nil {
		return staleError(t, err)
	}
	if len(unreadable) == 0 {
		return nil
	}
	var missing []string
	for _, i := range unreadable {
		if i >= 0 && i < len(paths) {
			missing = append(missing, paths[i])
		}
	}
	return fmt.Errorf("no such file in the browser: %s; the input was left empty", strings.Join(missing, ", "))
}

// unreadableFilesJS returns the indexes of the input's files whose first
// chunk cannot be read (a missing path reads as an empty file until then),
// plus every index past the files the input holds, and empties the input
// when there are any.
const unreadableFilesJS = `async function(n) {
  const files = Array.from(this.files || []), bad = [];
  for (let i = 0; i < files.length; i++) {
    try {
      const r = files[i].stream().getReader();
      await r.read();
      r.cancel();
    } catch (e) { bad.push(i); }
  }
  for (let i = files.length; i < n; i++) bad.push(i);
  if (bad.length) this.value = "";
  return bad;
}`

// Viewport is an emulated screen.
type Viewport struct {
	Name          string `json:"name"`
	Width, Height int
	Mobile        bool
	Scale         float64
}

// Viewports are the presets check_page and visual baselines use.
var Viewports = map[string]Viewport{
	"mobile":  {Name: "mobile", Width: 390, Height: 844, Mobile: true, Scale: 1},
	"tablet":  {Name: "tablet", Width: 820, Height: 1180, Mobile: true, Scale: 1},
	"desktop": {Name: "desktop", Width: 1440, Height: 900, Scale: 1},
}

// ParseViewport accepts a preset name or WIDTHxHEIGHT.
func ParseViewport(s string) (Viewport, error) {
	if v, ok := Viewports[s]; ok {
		return v, nil
	}
	var w, h int
	if n, err := fmt.Sscanf(s, "%dx%d", &w, &h); err == nil && n == 2 && w >= 200 && w <= 3840 && h >= 200 && h <= 3840 {
		return Viewport{Name: s, Width: w, Height: h, Scale: 1}, nil
	}
	return Viewport{}, fmt.Errorf("unknown viewport %q: use mobile, tablet, desktop or WIDTHxHEIGHT (200..3840)", s)
}

func (b *Browser) emulate(ctx context.Context, tab *Tab, v *Viewport) error {
	if v == nil {
		if err := b.call(ctx, tab, "Emulation.clearDeviceMetricsOverride", nil, nil); err != nil {
			return err
		}
		return b.call(ctx, tab, "Emulation.setTouchEmulationEnabled", map[string]any{"enabled": false}, nil)
	}
	if err := b.call(ctx, tab, "Emulation.setDeviceMetricsOverride", map[string]any{"width": v.Width, "height": v.Height,
		"deviceScaleFactor": v.Scale, "mobile": v.Mobile}, nil); err != nil {
		return err
	}
	return b.call(ctx, tab, "Emulation.setTouchEmulationEnabled", map[string]any{"enabled": v.Mobile}, nil)
}
