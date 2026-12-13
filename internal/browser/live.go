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
	if err := b.call(ctx, tab, "Page.startScreencast", map[string]any{"format": "jpeg", "quality": 60, "maxWidth": maxWidth, "maxHeight": maxWidth, "everyNthFrame": 1}, nil); err != nil {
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
// for the agent's call on the tab.
func (b *Browser) Still(ctx context.Context, tabID string, maxWidth int) ([]byte, FrameInfo, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return nil, FrameInfo{}, err
	}
	return still(ctx, func(ctx context.Context, method string, params, out any) error {
		return b.call(ctx, tab, method, params, out)
	}, maxWidth)
}

// still takes one JPEG of a page's viewport through call, scaled down to
// maxWidth, with the viewport's size in CSS pixels.
func still(ctx context.Context, call func(ctx context.Context, method string, params, out any) error, maxWidth int) ([]byte, FrameInfo, error) {
	var m struct {
		CSSVisualViewport struct {
			ClientWidth  float64 `json:"clientWidth"`
			ClientHeight float64 `json:"clientHeight"`
		} `json:"cssVisualViewport"`
	}
	if err := call(ctx, "Page.getLayoutMetrics", nil, &m); err != nil {
		return nil, FrameInfo{}, err
	}
	info := FrameInfo{DeviceWidth: m.CSSVisualViewport.ClientWidth, DeviceHeight: m.CSSVisualViewport.ClientHeight}
	p := map[string]any{"format": "jpeg", "quality": 60}
	if w := info.DeviceWidth; w > 0 && maxWidth > 0 && w > float64(maxWidth) {
		p["clip"] = map[string]any{"x": 0, "y": 0, "width": w, "height": info.DeviceHeight, "scale": float64(maxWidth) / w}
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
		return b.callSession(ctx, tab, tab.session, method, params, res)
	}, req)
}
