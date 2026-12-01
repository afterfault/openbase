// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package privacy holds the privacy setting of projects and sessions and the
// masking of form fields in stored screenshots and recordings.
package privacy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"sync"
	"time"
)

// Level is a privacy setting.
type Level string

const (
	// Standard masks form fields in recordings and screenshots. It is the
	// default.
	Standard Level = "standard"
	// Strict also stores no recordings and no screenshots.
	Strict Level = "strict"
)

// Parse reads a setting; "" is Standard.
func Parse(s string) (Level, error) {
	switch Level(s) {
	case "", Standard:
		return Standard, nil
	case Strict:
		return Strict, nil
	}
	return "", fmt.Errorf("must be %s or %s", Standard, Strict)
}

// Effective is the stricter of a project's and a session's settings: a
// session can raise its project's setting, never lower it.
func Effective(project, session Level) Level {
	if project == Strict || session == Strict {
		return Strict
	}
	return Standard
}

// fieldSelector matches the elements whose content is masked: text-entry
// inputs, text areas, selects, editable regions and embedded frames (payment
// forms often live in one).
const fieldSelector = "input:not([type=hidden]):not([type=submit]):not([type=button]):not([type=reset]):not([type=image]):not([type=checkbox]):not([type=radio]):not([type=range]):not([type=color]),textarea,select,[contenteditable]:not([contenteditable=false]),iframe,frame,embed,object"

// maxFields caps a report. A page with more fields than this is masked
// whole.
const maxFields = 2000

// FieldsScript is a JavaScript expression that reports the page's form fields
// as a JSON string (see Fields). With all, it lists fields outside the
// viewport too, for full-page screenshots. It walks open shadow roots, and
// measures the fields in closed ones that the last ScanClosed in its world
// handed it; the report says whether there was one.
func FieldsScript(all bool) string {
	return "(()=>{const all=" + fmt.Sprint(all) + ",r=[],sel=" + quote(fieldSelector) + ",seen=new Set;let over=false;" +
		"const m=(e)=>{if(seen.has(e))return;seen.add(e);if(r.length>=" + fmt.Sprint(maxFields) + "){over=true;return}const b=e.getBoundingClientRect();" +
		"if(b.width>0&&b.height>0&&(all||(b.bottom>0&&b.right>0&&b.top<innerHeight&&b.left<innerWidth)))r.push([b.left,b.top,b.width,b.height])};" +
		"const walk=(root)=>{for(const e of root.querySelectorAll(sel)){m(e);if(over)return}" +
		"for(const e of root.querySelectorAll('*'))if(e.shadowRoot)walk(e.shadowRoot)};walk(document);" +
		"const k=globalThis." + closedGlobal + ";if(k){if(k.over)over=true;for(const e of k.e)if(e.isConnected&&e.matches(sel))m(e)}" +
		"return JSON.stringify({w:innerWidth,h:innerHeight,x:scrollX,y:scrollY,t:Date.now(),over,c:!!k,r})})()"
}

// closedGlobal is where ScanClosed leaves the fields of closed shadow roots,
// in an isolated world page scripts cannot see.
const closedGlobal = "__openbaseClosed"

// closedGroup is the CDP object group of the nodes ScanClosed resolves.
const closedGroup = "openbase-closed-fields"

// maxClosedFields caps a scan; a page with more fields than this in closed
// shadow roots is masked whole.
const maxClosedFields = 500

// Caller sends one CDP command to a page's target session.
type Caller func(ctx context.Context, method string, params map[string]any, out any) error

// ScanClosed finds the form fields inside the main document's closed shadow
// roots, which no page or isolated-world script can reach, and hands them to
// FieldsScript in the isolated world with execution context world. It reads
// the document through DOMSnapshot, which reaches into closed roots; a field
// that went away before it was resolved makes the next reports cover the
// whole image.
func ScanClosed(ctx context.Context, call Caller, world int) error {
	var snap json.RawMessage
	if err := call(ctx, "DOMSnapshot.captureSnapshot", map[string]any{"computedStyles": []string{}}, &snap); err != nil {
		return err
	}
	ids, over, err := ClosedFields(snap)
	if err != nil {
		return err
	}
	defer func() {
		// Bounded: a page whose load is held answers nothing until the
		// hold is decided, and the caller has given up on it already.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = call(rctx, "Runtime.releaseObjectGroup", map[string]any{"objectGroup": closedGroup}, nil)
	}()
	args := []map[string]any{{"value": over}}
	for _, id := range ids {
		var o struct {
			Object struct {
				ObjectID string `json:"objectId"`
			} `json:"object"`
		}
		if err := call(ctx, "DOM.resolveNode", map[string]any{"backendNodeId": id, "executionContextId": world, "objectGroup": closedGroup}, &o); err != nil || o.Object.ObjectID == "" {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			args[0]["value"] = true
			continue
		}
		args = append(args, map[string]any{"objectId": o.Object.ObjectID})
	}
	var out struct {
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := call(ctx, "Runtime.callFunctionOn", map[string]any{"executionContextId": world, "functionDeclaration": "function(over,...e){globalThis." + closedGlobal + "={over,e}}", "arguments": args, "silent": true}, &out); err != nil {
		return err
	}
	if out.ExceptionDetails != nil {
		return errors.New("handing over closed shadow root fields failed: " + out.ExceptionDetails.Text)
	}
	return nil
}

// Scanner paces the closed shadow root scans of a page that reports its
// fields continuously.
type Scanner struct {
	mu      sync.Mutex
	running bool
	next    time.Time
}

// Start reports whether a scan should start now, after report f: at once
// when f's world has had none (a new document), otherwise once the pause
// after the last scan is over. The caller runs the scan and then calls Done.
func (s *Scanner) Start(now time.Time, f Fields) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running || (f.C && now.Before(s.next)) {
		return false
	}
	s.running = true
	return true
}

// Done ends a scan that ran from start to end. The next one waits half a
// second, or ten times as long as this one took, up to ten seconds.
func (s *Scanner) Done(start, end time.Time) {
	gap := min(max(500*time.Millisecond, 10*end.Sub(start)), 10*time.Second)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running, s.next = false, end.Add(gap)
}

// closedFieldNames are the elements a scan hands over; FieldsScript checks
// each against fieldSelector itself.
var closedFieldNames = map[string]bool{"INPUT": true, "TEXTAREA": true, "SELECT": true, "IFRAME": true, "FRAME": true, "EMBED": true, "OBJECT": true}

// ClosedFields reads a DOMSnapshot.captureSnapshot result and returns the
// backend node ids of the main document's fields that sit inside a closed
// shadow root at any depth, and over when there are more than a scan hands
// over.
func ClosedFields(snapshot []byte) (ids []int, over bool, err error) {
	var s struct {
		Documents []struct {
			Nodes struct {
				ParentIndex    []int   `json:"parentIndex"`
				NodeName       []int   `json:"nodeName"`
				BackendNodeID  []int   `json:"backendNodeId"`
				Attributes     [][]int `json:"attributes"`
				ShadowRootType struct {
					Index []int `json:"index"`
					Value []int `json:"value"`
				} `json:"shadowRootType"`
			} `json:"nodes"`
		} `json:"documents"`
		Strings []string `json:"strings"`
	}
	if err := json.Unmarshal(snapshot, &s); err != nil {
		return nil, false, err
	}
	if len(s.Documents) == 0 {
		return nil, false, errors.New("the snapshot has no document")
	}
	str := func(i int) string {
		if i < 0 || i >= len(s.Strings) {
			return ""
		}
		return s.Strings[i]
	}
	n := s.Documents[0].Nodes // the main frame's document comes first
	closed := make([]bool, len(n.ParentIndex))
	rt := n.ShadowRootType
	for i, ix := range rt.Index {
		if i < len(rt.Value) && ix >= 0 && ix < len(closed) && str(rt.Value[i]) == "closed" {
			closed[ix] = true
		}
	}
	// Nodes come in document order, parents first, so one pass carries a
	// closed root down to everything under it.
	for i, p := range n.ParentIndex {
		if p >= 0 && p < i && closed[p] {
			closed[i] = true
		}
	}
	for i := range closed {
		if !closed[i] || i >= len(n.BackendNodeID) {
			continue
		}
		field := i < len(n.NodeName) && closedFieldNames[str(n.NodeName[i])]
		if !field && i < len(n.Attributes) {
			a := n.Attributes[i]
			for j := 0; j+1 < len(a); j += 2 {
				if str(a[j]) == "contenteditable" {
					field = true
				}
			}
		}
		if !field {
			continue
		}
		if len(ids) == maxClosedFields {
			return ids, true, nil
		}
		ids = append(ids, n.BackendNodeID[i])
	}
	return ids, false, nil
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Fields is one report of FieldsScript: the viewport's size and scroll
// offset, when it was taken (ms since the epoch), and each field's box in
// viewport CSS pixels (x, y, width, height). Over means the page had more
// fields than a report lists; C means its world had a scan of the closed
// shadow roots (ScanClosed).
type Fields struct {
	W, H, X, Y, T float64
	Over, C       bool
	R             [][4]float64
}

// ParseFields reads a report.
func ParseFields(s string) (Fields, error) {
	var f Fields
	if len(s) > 1<<20 {
		return f, errors.New("field report too large")
	}
	if err := json.Unmarshal([]byte(s), &f); err != nil {
		return f, err
	}
	if !(f.W > 0) || !(f.H > 0) || math.IsInf(f.W, 0) || math.IsInf(f.H, 0) {
		return f, errors.New("field report has no viewport")
	}
	return f, nil
}

// Box is a rectangle in CSS pixels.
type Box struct{ X, Y, W, H float64 }

// everything covers any image.
var everything = Box{-1e7, -1e7, 2e7, 2e7}

// Boxes are the report's fields shifted by (dx, dy) CSS pixels. A report
// that hit the field cap, or that had no scan of the closed shadow roots,
// covers the whole image.
func (f Fields) Boxes(dx, dy float64) []Box {
	if !f.C {
		return []Box{everything}
	}
	return f.boxes(dx, dy)
}

// boxes is Boxes for a report used next to one that had a scan.
func (f Fields) boxes(dx, dy float64) []Box {
	if f.Over {
		return []Box{everything}
	}
	out := make([]Box, 0, len(f.R))
	for _, r := range f.R {
		out = append(out, Box{r[0] + dx, r[1] + dy, r[2], r[3]})
	}
	return out
}

// Between is the fields of two reports taken before and after a frame: both
// reports' boxes, and for each field at the same place in both lists, the box
// that spans its two positions, which covers it while it moved (a scroll).
// When neither report had a scan of the closed shadow roots, it covers
// everything.
func Between(before, after Fields) []Box {
	if !before.C && !after.C {
		return []Box{everything}
	}
	a, b := before.boxes(0, 0), after.boxes(0, 0)
	out := append(append([]Box(nil), a...), b...)
	for i := range min(len(a), len(b)) {
		x0, y0 := math.Min(a[i].X, b[i].X), math.Min(a[i].Y, b[i].Y)
		x1, y1 := math.Max(a[i].X+a[i].W, b[i].X+b[i].W), math.Max(a[i].Y+a[i].H, b[i].Y+b[i].H)
		out = append(out, Box{x0, y0, x1 - x0, y1 - y0})
	}
	return out
}

// Pick returns, from reports oldest first, the last one taken at or before
// t0 (before), the first taken at or after t1 (next), and the first taken at
// or after t1 whose world had a scan of the closed shadow roots (scanned).
// Each is nil when there is none. A frame is masked with before and scanned;
// next serves when no scanned report comes in time.
func Pick(reports []Fields, t0, t1 float64) (before, next, scanned *Fields) {
	for i := range reports {
		r := &reports[i]
		if r.T <= t0 {
			before = r
		}
		if r.T >= t1 {
			if next == nil {
				next = r
			}
			if scanned == nil && r.C {
				scanned = r
			}
		}
	}
	return before, next, scanned
}

// pad widens every box, in image pixels, so a field's border, focus ring and
// anti-aliased edge are covered too.
const pad = 3

// fill is the colour masked areas are painted.
var fill = color.Gray{Y: 0x80}

// Mask paints boxes over a JPEG or PNG image that shows viewWidth CSS pixels
// across, and returns the image in its own format. An image with nothing to
// paint is returned as it is.
func Mask(img []byte, viewWidth float64, boxes []Box) ([]byte, error) {
	if len(boxes) == 0 {
		return img, nil
	}
	if !(viewWidth > 0) || math.IsInf(viewWidth, 0) {
		return nil, errors.New("mask: no view width")
	}
	src, format, err := image.Decode(bytes.NewReader(img))
	if err != nil {
		return nil, err
	}
	bounds := src.Bounds()
	scale := float64(bounds.Dx()) / viewWidth
	dst := image.NewRGBA(bounds)
	draw.Draw(dst, bounds, src, bounds.Min, draw.Src)
	painted := false
	for _, b := range boxes {
		r := image.Rect(
			clamp(math.Floor(b.X*scale))-pad, clamp(math.Floor(b.Y*scale))-pad,
			clamp(math.Ceil((b.X+b.W)*scale))+pad, clamp(math.Ceil((b.Y+b.H)*scale))+pad,
		).Add(bounds.Min).Intersect(bounds)
		if !r.Empty() {
			draw.Draw(dst, r, image.NewUniform(fill), image.Point{}, draw.Src)
			painted = true
		}
	}
	if !painted {
		return img, nil
	}
	var out bytes.Buffer
	switch format {
	case "png":
		err = png.Encode(&out, dst)
	case "jpeg":
		err = jpeg.Encode(&out, dst, &jpeg.Options{Quality: 75})
	default:
		err = fmt.Errorf("mask: unsupported image format %q", format)
	}
	if err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// clamp keeps a pixel coordinate inside int range; NaN becomes 0.
func clamp(v float64) int {
	switch {
	case math.IsNaN(v):
		return 0
	case v > 1e8:
		return 1e8
	case v < -1e8:
		return -1e8
	}
	return int(v)
}
