// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"time"
)

// liveQuality is the JPEG quality of live-view frames: below about 80, small
// text gets visible noise around it.
const liveQuality = 80

// FrameInfo is a screencast frame's geometry: the page's viewport in CSS
// pixels, which a viewer's input coordinates are in.
type FrameInfo struct {
	DeviceWidth  float64
	DeviceHeight float64
}

// Watch streams the tab's screencast to fn, one JPEG at most maxWidth wide
// per frame, until stop is called. Chromium sends a frame when the page's
// look changes, so a still page sends one and then none. It takes no tab
// lock: the agent's calls on the tab go on as before. A tab that is being
// recorded cannot be watched, and the other way round. fn runs on the
// browser's event loop: it must only keep the frame, never block.
func (b *Browser) Watch(ctx context.Context, tabID string, maxWidth int, fn func(jpeg []byte, info FrameInfo)) (stop func(), err error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	if tab.frames != nil || tab.live != nil {
		b.mu.Unlock()
		return nil, fmt.Errorf("tab %s is already being recorded or watched", tab.ID)
	}
	tab.live = fn
	b.mu.Unlock()
	unwatch := func() {
		b.mu.Lock()
		tab.live = nil
		b.mu.Unlock()
	}
	if err := b.call(ctx, tab, "Page.startScreencast", map[string]any{"format": "jpeg", "quality": liveQuality, "maxWidth": maxWidth, "maxHeight": maxWidth, "everyNthFrame": 1}, nil); err != nil {
		unwatch()
		return nil, err
	}
	return func() {
		unwatch()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = b.call(ctx, tab, "Page.stopScreencast", nil, nil)
	}, nil
}

// Still is the tab's look now, a JPEG at most maxWidth wide, for a viewer
// whose screencast has sent no frame yet: Chromium sends one only when the
// page's look changes. Like Watch it takes no tab lock, so it does not wait
// for the agent's call on the tab (only for a screenshot being taken).
func (b *Browser) Still(ctx context.Context, tabID string, maxWidth int) ([]byte, FrameInfo, error) {
	return b.liveStill(ctx, tabID, maxWidth, 1)
}

// SharpStill is Still drawn at up to twice the page's own scale and at most
// maxWidth wide: text a high-density screen shows crisp, where the
// screencast copies the browser's surface as it is. The page sees nothing
// of it: no resize, and the same devicePixelRatio. Chromium sends up to two
// screencast frames right after it, the second the page as it was.
func (b *Browser) SharpStill(ctx context.Context, tabID string, maxWidth int) ([]byte, FrameInfo, error) {
	return b.liveStill(ctx, tabID, maxWidth, 2)
}

func (b *Browser) liveStill(ctx context.Context, tabID string, maxWidth int, scale float64) ([]byte, FrameInfo, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return nil, FrameInfo{}, err
	}
	// Two captures at once can both come out at one of their scales.
	for !tab.shot.TryLock() {
		select {
		case <-ctx.Done():
			return nil, FrameInfo{}, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer tab.shot.Unlock()
	return still(ctx, func(ctx context.Context, method string, params, out any) error {
		return b.call(ctx, tab, method, params, out)
	}, maxWidth, scale)
}

// still takes one JPEG of a page's viewport through call, scaled by maxScale
// or less so that it is at most maxWidth wide, with the viewport's size in
// CSS pixels.
func still(ctx context.Context, call func(ctx context.Context, method string, params, out any) error, maxWidth int, maxScale float64) ([]byte, FrameInfo, error) {
	var m struct {
		CSSVisualViewport struct {
			PageX        float64 `json:"pageX"`
			PageY        float64 `json:"pageY"`
			ClientWidth  float64 `json:"clientWidth"`
			ClientHeight float64 `json:"clientHeight"`
		} `json:"cssVisualViewport"`
	}
	if err := call(ctx, "Page.getLayoutMetrics", nil, &m); err != nil {
		return nil, FrameInfo{}, err
	}
	v := m.CSSVisualViewport
	info := FrameInfo{DeviceWidth: v.ClientWidth, DeviceHeight: v.ClientHeight}
	p := map[string]any{"format": "jpeg", "quality": liveQuality}
	if v.ClientWidth > 0 && maxWidth > 0 {
		if scale := min(maxScale, float64(maxWidth)/v.ClientWidth); scale != 1 {
			// The clip is in the document's coordinates: a scrolled page
			// starts at its scroll position.
			p["clip"] = map[string]any{"x": v.PageX, "y": v.PageY, "width": v.ClientWidth, "height": v.ClientHeight, "scale": scale}
		}
	}
	var shot struct {
		Data []byte `json:"data"`
	}
	if err := call(ctx, "Page.captureScreenshot", p, &shot); err != nil {
		return nil, FrameInfo{}, err
	}
	return shot.Data, info, nil
}

// liveInputMethods are the CDP calls a person's live view makes on a tab:
// what a person does on a page.
var liveInputMethods = map[string]bool{
	"Input.dispatchMouseEvent": true, "Input.dispatchKeyEvent": true, "Input.insertText": true,
	"Page.navigate": true, "Page.reload": true, "Page.getNavigationHistory": true, "Page.navigateToHistoryEntry": true,
}

// LiveInput makes one of a person's live-view calls on the tab and returns
// its result. Only those calls are allowed. It takes no tab lock: it is
// meant for a person who holds control, while the agent's calls wait.
func (b *Browser) LiveInput(ctx context.Context, tabID, method string, params map[string]any) (json.RawMessage, error) {
	if !liveInputMethods[method] {
		return nil, fmt.Errorf("%s is not live-view input", method)
	}
	tab, err := b.tab(tabID)
	if err != nil {
		return nil, err
	}
	p := maps.Clone(params)
	if p == nil {
		p = map[string]any{}
	}
	var out json.RawMessage
	if err := b.callSession(ctx, tab, tab.session, method, p, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// InspectTab is Inspect on one of the browser's tabs, over the browser's
// own connection.
func (b *Browser) InspectTab(ctx context.Context, tabID string, req InspectRequest) (Inspection, []byte, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return Inspection{}, nil, err
	}
	return inspect(ctx, func(ctx context.Context, method string, params, res any) error {
		if method == "Page.captureScreenshot" {
			tab.shot.Lock()
			defer tab.shot.Unlock()
		}
		return b.callSession(ctx, tab, tab.session, method, params, res)
	}, req)
}
