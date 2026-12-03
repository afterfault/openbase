// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"time"
)

// The calls below serve the browse command line (openbase b): page reads and
// settings that the MCP tools do not expose.

// SetViewport sets a tab's viewport size, or with v nil gives the tab the
// browser window's own size again.
func (b *Browser) SetViewport(ctx context.Context, tabID string, v *Viewport) error {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return err
	}
	defer b.release(tab)
	return b.emulate(ctx, tab, v)
}

// PDF prints a tab's page to PDF, backgrounds included. Chrome prints only
// when it runs headless.
func (b *Browser) PDF(ctx context.Context, tabID string) ([]byte, error) {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return nil, err
	}
	defer b.release(tab)
	var r struct {
		Data []byte `json:"data"`
	}
	if err := b.call(ctx, tab, "Page.printToPDF", map[string]any{"printBackground": true}, &r); err != nil {
		return nil, err
	}
	return r.Data, nil
}

// Cookie is a cookie of the connection's browser context.
type Cookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires"`
	HTTPOnly bool    `json:"httpOnly"`
	Secure   bool    `json:"secure"`
	Session  bool    `json:"session"`
	SameSite string  `json:"sameSite,omitempty"`
}

// Cookies lists the cookies of the connection's browser context (of the
// whole browser for a connection without a context of its own).
func (b *Browser) Cookies(ctx context.Context) ([]Cookie, error) {
	params := map[string]any{}
	if b.browserContext != "" {
		params["browserContextId"] = b.browserContext
	}
	var r struct {
		Cookies []Cookie `json:"cookies"`
	}
	if err := b.c.call(ctx, "", "Storage.getCookies", params, &r); err != nil {
		return nil, err
	}
	return r.Cookies, nil
}

const outerHTMLJS = `function() { return this.outerHTML; }`

// HTML returns the outer HTML of the target, or of the whole document when
// the target is empty.
func (b *Browser) HTML(ctx context.Context, tabID string, t Target) (string, error) {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return "", err
	}
	defer b.release(tab)
	var s string
	if t.Ref == "" && t.Selector == "" {
		err := b.eval(ctx, tab, "document.documentElement.outerHTML", &s)
		return s, err
	}
	err = b.retry(ctx, tab, t, func(t Target) error {
		id, err := b.node(ctx, tab, t)
		if err != nil {
			return err
		}
		if err := b.callOn(ctx, tab, id, outerHTMLJS, nil, &s); err != nil {
			return staleError(t, err)
		}
		return nil
	})
	return s, err
}

// PageMetrics measures the tab's current page as it loaded, without loading
// it again; the request counts cover the requests since its navigation.
func (b *Browser) PageMetrics(ctx context.Context, tabID string) (Metrics, error) {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return Metrics{}, err
	}
	m, err := b.metrics(ctx, tab)
	b.release(tab)
	if err != nil {
		return Metrics{}, err
	}
	reqs, _ := b.Requests(NetworkFilter{Since: b.NavStart(tab.ID), Tab: tab.ID})
	for _, r := range reqs {
		m.Requests++
		m.TransferBytes += r.Bytes
		if r.Failed() {
			m.FailedRequests++
		}
	}
	return m, nil
}

// metrics reads the page's performance entries (metricsJS).
func (b *Browser) metrics(ctx context.Context, tab *Tab) (Metrics, error) {
	var raw struct {
		TTFB, DCL, Load, FCP, LCP, CLS float64
		Long                           []float64
	}
	var v json.RawMessage
	if err := b.eval(ctx, tab, metricsJS, &v); err != nil {
		return Metrics{}, err
	}
	if err := json.Unmarshal(v, &raw); err != nil {
		return Metrics{}, err
	}
	m := Metrics{TTFB: round(raw.TTFB), FCP: round(raw.FCP), LCP: round(raw.LCP), CLS: float64(int(raw.CLS*1000)) / 1000,
		DOMContentLoaded: round(raw.DCL), Load: round(raw.Load), LongTasks: len(raw.Long)}
	for _, d := range raw.Long {
		m.LongestTask = max(m.LongestTask, round(d))
		m.TotalBlockingTime += max(0, d-50)
	}
	m.TotalBlockingTime = round(m.TotalBlockingTime)
	return m, nil
}

// annotateJS draws a labelled box over an element (this) in a layer of its
// own, positioned in document coordinates so full-page captures show it too.
const annotateJS = `function(label) {
  let root = document.getElementById("__openbase_annotations");
  if (!root) {
    root = document.createElement("div");
    root.id = "__openbase_annotations";
    root.style.cssText = "position:absolute;left:0;top:0;width:0;height:0;overflow:visible;z-index:2147483647;pointer-events:none";
    document.documentElement.appendChild(root);
  }
  const r = this.getBoundingClientRect();
  if (r.width === 0 && r.height === 0) return false;
  const box = document.createElement("div");
  box.style.cssText = "position:absolute;box-sizing:border-box;border:2px solid #e5161b;left:" + (r.left + scrollX) + "px;top:" + (r.top + scrollY) + "px;width:" + r.width + "px;height:" + r.height + "px";
  const tag = document.createElement("span");
  tag.textContent = label;
  tag.style.cssText = "position:absolute;left:-2px;top:" + (r.top + scrollY >= 14 ? "-14px" : "0") + ";background:#e5161b;color:#fff;font:bold 11px/14px monospace;padding:0 3px;white-space:nowrap";
  box.appendChild(tag);
  root.appendChild(box);
  return true;
}`

// Annotated captures the page with a red box and a label over each element
// in labels (backend node ID to label), then takes the boxes away. It
// returns the image and how many elements had a box to draw.
func (b *Browser) Annotated(ctx context.Context, tabID string, labels map[int64]string, o ScreenshotOptions) ([]byte, int, error) {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return nil, 0, err
	}
	defer b.release(tab)
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = b.eval(cctx, tab, `(() => { const e = document.getElementById("__openbase_annotations"); if (e) e.remove(); return true; })()`, nil)
	}()
	drawn := 0
	for id, label := range labels {
		var ok bool
		if b.callOn(ctx, tab, id, annotateJS, []any{label}, &ok) == nil && ok {
			drawn++
		}
	}
	shot, err := b.screenshot(ctx, tab, o)
	return shot, drawn, err
}
