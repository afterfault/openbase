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
	"unicode"
	"unicode/utf8"
)

// InspectRequest is what a person pointed at in a page: a point, or a box
// when W and H are set, in the page's CSS pixels relative to the viewport.
type InspectRequest struct {
	X, Y, W, H float64
}

// Box is a rectangle in CSS pixels relative to the viewport.
type Box struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Clip is an ancestor that cuts off part of the element.
type Clip struct {
	Path     string `json:"path"`
	Overflow string `json:"overflow"`
	Box      Box    `json:"box"`
}

// SourceLocation is where an element comes from in the app's source, when
// a SourceLocator can tell (dev builds with source attribution).
type SourceLocation struct {
	File   string `json:"file"`
	Line   int    `json:"line,omitempty"`
	Column int    `json:"column,omitempty"`
	// Component is the UI component that rendered the element, if known.
	Component string `json:"component,omitempty"`
}

// Inspection describes the element a person pointed at. Every string that
// comes from the page (Tag, Path, Text, Name, Role, styles, URL, Title) is
// page content: cleaned of control characters and cut short, but not
// trusted.
type Inspection struct {
	Ref     string            `json:"ref"`
	Role    string            `json:"role,omitempty"`
	Name    string            `json:"name,omitempty"`
	Tag     string            `json:"tag"`
	Path    string            `json:"path"`
	Text    string            `json:"text,omitempty"`
	Box     Box               `json:"box"`
	Visible *Box              `json:"visible,omitempty"`
	Styles  map[string]string `json:"styles"`
	// ZIndex is the z-index that decides the element's stacking: its own,
	// or that of the nearest positioned ancestor that sets one.
	ZIndex    string          `json:"zIndex"`
	ClippedBy []Clip          `json:"clippedBy,omitempty"`
	CoveredBy string          `json:"coveredBy,omitempty"`
	Pointed   Box             `json:"pointed"`
	Viewport  Box             `json:"viewport"`
	URL       string          `json:"url"`
	Title     string          `json:"title,omitempty"`
	Source    *SourceLocation `json:"source,omitempty"`
}

// SourceQuery is what a SourceLocator gets: a way to send CDP commands to
// the page, and the element as a Runtime object id in the inspector's
// isolated world.
type SourceQuery struct {
	Call     func(ctx context.Context, method string, params, out any) error
	ObjectID string
	Ref      string
}

// SourceLocator finds the source location of an inspected element, when
// set (for example from a dev server's source attribution). Nil leaves
// Inspection.Source empty. An error is ignored: the rest of the inspection
// still stands.
var SourceLocator func(ctx context.Context, q SourceQuery) (*SourceLocation, error)

// cropMax is the largest side of an inspection's crop screenshot.
const cropMax = 1200

const inspectGroup = "openbase-inspect"

// pickJS finds the element under a point, or the smallest element holding
// a whole box, looking into open shadow roots. It runs in an isolated world,
// so page scripts cannot change what it sees of the DOM API.
const pickJS = `(function(q){
  function deep(x, y) {
    var el = document.elementFromPoint(x, y);
    while (el && el.shadowRoot) {
      var inner = el.shadowRoot.elementFromPoint(x, y);
      if (!inner || inner === el) break;
      el = inner;
    }
    return el;
  }
  function up(n) { return n.parentNode instanceof ShadowRoot ? n.parentNode.host : n.parentElement; }
  if (!(q.w > 0 && q.h > 0)) return deep(q.x, q.y);
  var pts = [[q.x+1,q.y+1],[q.x+q.w-1,q.y+1],[q.x+1,q.y+q.h-1],[q.x+q.w-1,q.y+q.h-1],[q.x+q.w/2,q.y+q.h/2]];
  var els = pts.map(function(p){ return deep(p[0], p[1]); }).filter(Boolean);
  if (!els.length) return null;
  var chain = [], n = els[0];
  while (n) { chain.push(n); n = up(n); }
  for (var i = 0; i < chain.length; i++) {
    var c = chain[i], all = true;
    for (var j = 1; j < els.length; j++) {
      var m = els[j], hit = false;
      while (m) { if (m === c) { hit = true; break; } m = up(m); }
      if (!hit) { all = false; break; }
    }
    if (all) return c;
  }
  return chain[chain.length - 1];
})`

// inspectJS reads the element's path, box, styles, clipping and stacking.
const inspectJS = `function(){
  var el = this;
  function up(n) { return n.parentNode instanceof ShadowRoot ? n.parentNode.host : n.parentElement; }
  function part(n) {
    var s = n.localName;
    if (n.id) return s + '#' + CSS.escape(n.id);
    var p = n.parentNode;
    if (p && p.children) {
      var same = 0, idx = 0;
      for (var i = 0; i < p.children.length; i++) {
        if (p.children[i].localName === n.localName) { same++; if (p.children[i] === n) idx = same; }
      }
      if (same > 1) s += ':nth-of-type(' + idx + ')';
    }
    return s;
  }
  function path(n) {
    var parts = [];
    while (n && n.nodeType === 1) {
      parts.unshift(part(n));
      if (n.id) break;
      if (n.parentNode instanceof ShadowRoot) { parts.unshift('>>>'); n = n.parentNode.host; continue; }
      n = n.parentElement;
    }
    return parts.join(' ');
  }
  function box(r) { return {x: r.left, y: r.top, width: r.width, height: r.height}; }
  function topAt(x, y) {
    var t = document.elementFromPoint(x, y);
    while (t && t.shadowRoot) { var inner = t.shadowRoot.elementFromPoint(x, y); if (!inner || inner === t) break; t = inner; }
    return t;
  }
  var cs = getComputedStyle(el), r = el.getBoundingClientRect();
  var styles = {};
  ['display','position','overflow','overflowX','overflowY','zIndex','color','backgroundColor','opacity','visibility',
   'fontSize','fontFamily','fontWeight','lineHeight','textOverflow','whiteSpace','pointerEvents','transform'].forEach(function(k){ styles[k] = String(cs[k]); });
  var vis = {l: Math.max(r.left, 0), t: Math.max(r.top, 0), r: Math.min(r.right, innerWidth), b: Math.min(r.bottom, innerHeight)};
  var clipped = [], z = cs.zIndex;
  for (var n = el; n; n = up(n)) {
    var s = getComputedStyle(n);
    if (z === 'auto' && n !== el && s.zIndex !== 'auto' && s.position !== 'static') z = s.zIndex;
    if (n === el) continue;
    if (s.overflowX !== 'visible' || s.overflowY !== 'visible' || s.clipPath !== 'none') {
      var pr = n.getBoundingClientRect();
      if (pr.left > r.left + 0.5 || pr.top > r.top + 0.5 || pr.right < r.right - 0.5 || pr.bottom < r.bottom - 0.5) {
        clipped.push({path: path(n), overflow: s.clipPath !== 'none' ? 'clip-path' : s.overflowX + ' ' + s.overflowY, box: box(pr)});
        vis.l = Math.max(vis.l, pr.left); vis.t = Math.max(vis.t, pr.top); vis.r = Math.min(vis.r, pr.right); vis.b = Math.min(vis.b, pr.bottom);
      }
    }
  }
  var visible = vis.r > vis.l && vis.b > vis.t ? {x: vis.l, y: vis.t, width: vis.r - vis.l, height: vis.b - vis.t} : null;
  var covered = '';
  if (visible) {
    var top = topAt(visible.x + visible.width / 2, visible.y + visible.height / 2), mine = false;
    for (var m = top; m; m = up(m)) { if (m === el) { mine = true; break; } }
    if (top && !mine) covered = path(top);
  }
  return {tag: el.localName, path: path(el), text: (el.innerText || el.textContent || '').slice(0, 400), box: box(r),
    visible: visible, styles: styles, zIndex: z, clippedBy: clipped, coveredBy: covered,
    viewport: {x: 0, y: 0, width: innerWidth, height: innerHeight}, scroll: {x: scrollX, y: scrollY, width: 0, height: 0},
    url: location.href, title: document.title};
}`

// Inspect connects to one page's CDP endpoint (a /devtools/page/<id>
// URL) and describes the element at req, with a PNG crop of the pointed
// area (nil when it could not be taken). A point with no element is an
// error.
func Inspect(ctx context.Context, endpoint, token string, req InspectRequest) (Inspection, []byte, error) {
	if err := req.valid(); err != nil {
		return Inspection{}, nil, err
	}
	c, err := dial(ctx, endpoint, token, nil)
	if err != nil {
		return Inspection{}, nil, err
	}
	defer c.close()
	return inspect(ctx, func(ctx context.Context, method string, params, res any) error {
		return c.call(ctx, "", method, params, res)
	}, req)
}

func (req InspectRequest) valid() error {
	for _, v := range []float64{req.X, req.Y, req.W, req.H} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 100000 {
			return errors.New("the point is outside the page")
		}
	}
	return nil
}

// inspect reads the element at the request's point through call, a page's
// CDP session.
func inspect(ctx context.Context, call func(ctx context.Context, method string, params, res any) error, req InspectRequest) (Inspection, []byte, error) {
	var out Inspection
	if err := req.valid(); err != nil {
		return out, nil, err
	}
	var tree struct {
		FrameTree struct {
			Frame struct {
				ID string `json:"id"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if err := call(ctx, "Page.getFrameTree", nil, &tree); err != nil {
		return out, nil, err
	}
	var world struct {
		ExecutionContextID int64 `json:"executionContextId"`
	}
	if err := call(ctx, "Page.createIsolatedWorld", map[string]any{"frameId": tree.FrameTree.Frame.ID, "worldName": inspectGroup}, &world); err != nil {
		return out, nil, err
	}
	defer func() {
		cctx, cancel := cleanup(ctx)
		defer cancel()
		_ = call(cctx, "Runtime.releaseObjectGroup", map[string]any{"objectGroup": inspectGroup}, nil)
	}()
	q, _ := json.Marshal(map[string]float64{"x": req.X, "y": req.Y, "w": req.W, "h": req.H})
	var picked struct {
		Result struct {
			ObjectID string `json:"objectId"`
			Subtype  string `json:"subtype"`
		} `json:"result"`
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}
	if err := call(ctx, "Runtime.evaluate", map[string]any{"expression": pickJS + "(" + string(q) + ")", "contextId": world.ExecutionContextID,
		"objectGroup": inspectGroup, "returnByValue": false}, &picked); err != nil {
		return out, nil, err
	}
	if picked.ExceptionDetails != nil || picked.Result.ObjectID == "" || picked.Result.Subtype == "null" {
		return out, nil, errors.New("there is no element at that point")
	}
	obj := picked.Result.ObjectID
	var described struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}
	if err := call(ctx, "Runtime.callFunctionOn", map[string]any{"objectId": obj, "functionDeclaration": inspectJS, "returnByValue": true}, &described); err != nil {
		return out, nil, err
	}
	if described.ExceptionDetails != nil {
		return out, nil, errors.New("could not read the element")
	}
	var d struct {
		Tag, Path, Text, ZIndex, CoveredBy, URL, Title string
		Box, Viewport, Scroll                          Box
		Visible                                        *Box
		Styles                                         map[string]string
		ClippedBy                                      []Clip
	}
	if err := json.Unmarshal(described.Result.Value, &d); err != nil {
		return out, nil, fmt.Errorf("could not read the element: %w", err)
	}
	var node struct {
		Node struct {
			BackendNodeID int64 `json:"backendNodeId"`
		} `json:"node"`
	}
	if err := call(ctx, "DOM.describeNode", map[string]any{"objectId": obj}, &node); err != nil {
		return out, nil, err
	}
	out = Inspection{Ref: Ref(node.Node.BackendNodeID), Tag: pageString(d.Tag, 40), Path: pageString(d.Path, 600), Text: pageString(d.Text, 300),
		Box: d.Box, Visible: d.Visible, ZIndex: pageString(d.ZIndex, 20), CoveredBy: pageString(d.CoveredBy, 600), Viewport: d.Viewport,
		URL: pageString(d.URL, 2000), Title: pageString(d.Title, 200), Styles: map[string]string{},
		Pointed: Box{X: req.X, Y: req.Y, Width: req.W, Height: req.H}}
	for k, v := range d.Styles {
		if len(out.Styles) < 40 {
			out.Styles[pageString(k, 40)] = pageString(v, 200)
		}
	}
	for i, cl := range d.ClippedBy {
		if i == 10 {
			break
		}
		out.ClippedBy = append(out.ClippedBy, Clip{Path: pageString(cl.Path, 600), Overflow: pageString(cl.Overflow, 40), Box: cl.Box})
	}
	var ax struct {
		Nodes []struct {
			Role *struct {
				Value any `json:"value"`
			} `json:"role"`
			Name *struct {
				Value any `json:"value"`
			} `json:"name"`
		} `json:"nodes"`
	}
	if call(ctx, "Accessibility.getPartialAXTree", map[string]any{"backendNodeId": node.Node.BackendNodeID, "fetchRelatives": false}, &ax) == nil && len(ax.Nodes) > 0 {
		if r := ax.Nodes[0].Role; r != nil && r.Value != nil {
			out.Role = pageString(fmt.Sprint(r.Value), 60)
		}
		if n := ax.Nodes[0].Name; n != nil && n.Value != nil {
			out.Name = pageString(fmt.Sprint(n.Value), 300)
		}
	}
	if SourceLocator != nil {
		if src, err := SourceLocator(ctx, SourceQuery{Call: call, ObjectID: obj, Ref: out.Ref}); err == nil && src != nil {
			src.File, src.Component = pageString(src.File, 500), pageString(src.Component, 200)
			out.Source = src
		}
	}
	return out, crop(ctx, call, req, out, d.Scroll), nil
}

// crop takes a PNG of the box pointed at, or of the element's visible part,
// with a margin, inside the viewport. Nil when there is nothing to take.
func crop(ctx context.Context, call func(context.Context, string, any, any) error, req InspectRequest, in Inspection, scroll Box) []byte {
	area := Box{X: req.X, Y: req.Y, Width: req.W, Height: req.H}
	if !(req.W > 0 && req.H > 0) {
		area = in.Box
		if in.Visible != nil {
			area = *in.Visible
		}
	}
	const margin = 8
	x0 := math.Max(area.X-margin, 0)
	y0 := math.Max(area.Y-margin, 0)
	x1 := math.Min(area.X+area.Width+margin, in.Viewport.Width)
	y1 := math.Min(area.Y+area.Height+margin, in.Viewport.Height)
	if x1-x0 < 1 || y1-y0 < 1 {
		return nil
	}
	scale := math.Min(1, cropMax/math.Max(x1-x0, y1-y0))
	var shot struct {
		Data string `json:"data"`
	}
	// The clip is in document coordinates.
	if call(ctx, "Page.captureScreenshot", map[string]any{"format": "png", "clip": map[string]float64{"x": x0 + scroll.X, "y": y0 + scroll.Y,
		"width": x1 - x0, "height": y1 - y0, "scale": scale}}, &shot) != nil {
		return nil
	}
	png, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		return nil
	}
	return png
}

// pageString cleans a string the page controls: valid UTF-8 on one line,
// no control or bidirectional formatting characters, at most n runes.
func pageString(s string, n int) string {
	return CleanText(s, n, false)
}

// CleanText cleans text from a page or a person for an agent to read:
// valid UTF-8, no control or bidirectional formatting characters, runs of
// spaces folded (line breaks kept when lines is set), at most n runes.
func CleanText(s string, n int, lines bool) string {
	s = strings.ToValidUTF8(s, string(utf8.RuneError))
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' && lines:
			return r
		case r == '\n' || r == '\t' || r == '\r':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r), r == 0x2028, r == 0x2029, r == 0xFEFF, r == 0x200B:
			return -1
		}
		return r
	}, s)
	if lines {
		parts := strings.Split(s, "\n")
		for i, p := range parts {
			parts[i] = strings.Join(strings.Fields(p), " ")
		}
		s = strings.TrimSpace(strings.Join(parts, "\n"))
	} else {
		s = strings.Join(strings.Fields(s), " ")
	}
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n]) + "..."
	}
	return s
}
