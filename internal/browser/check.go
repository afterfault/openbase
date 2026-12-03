// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// pageAuditJS finds layout overflow, low-contrast text and document-level
// accessibility gaps. It returns JSON-safe data.
const pageAuditJS = `(() => {
  const vw = document.documentElement.clientWidth;
  const describe = (e) => {
    let d = e.tagName.toLowerCase();
    if (e.id) d += "#" + e.id;
    else if (typeof e.className === "string" && e.className.trim()) d += "." + e.className.trim().split(/\s+/).slice(0, 2).join(".");
    const t = (e.innerText || e.getAttribute("aria-label") || "").trim().replace(/\s+/g, " ").slice(0, 50);
    return t ? d + " " + JSON.stringify(t) : d;
  };
  const visible = (e) => { const cs = getComputedStyle(e); if (cs.display === "none" || cs.visibility === "hidden" || +cs.opacity === 0) return false; const r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0; };
  const overflow = [];
  const docWidth = document.documentElement.scrollWidth;
  if (docWidth > vw + 1) {
    for (const e of document.body ? document.body.querySelectorAll("*") : []) {
      if (overflow.length >= 8) break;
      const r = e.getBoundingClientRect();
      if (r.right <= vw + 1 || r.width === 0 || !visible(e)) continue;
      const p = e.parentElement;
      if (p && p !== document.body && p.getBoundingClientRect().right > vw + 1) continue;
      let clipped = false;
      for (let a = e.parentElement; a && a !== document.body; a = a.parentElement) { const o = getComputedStyle(a).overflowX; if (o === "hidden" || o === "auto" || o === "scroll" || o === "clip") { clipped = true; break; } }
      if (!clipped) overflow.push({element: describe(e), right: Math.round(r.right), width: Math.round(r.width)});
    }
  }
  const parse = (c) => { const m = c.match(/rgba?\(([^)]+)\)/); if (!m) return null; const p = m[1].split(/[ ,\/]+/).filter(Boolean).map(Number); return {r: p[0], g: p[1], b: p[2], a: p.length > 3 ? p[3] : 1}; };
  const lum = (c) => { const f = (v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4); }; return 0.2126 * f(c.r) + 0.7152 * f(c.g) + 0.0722 * f(c.b); };
  const background = (e) => {
    let layers = [];
    for (let a = e; a; a = a.parentElement) {
      const cs = getComputedStyle(a);
      if (cs.backgroundImage && cs.backgroundImage !== "none") return null;
      const c = parse(cs.backgroundColor);
      if (c && c.a > 0) { layers.push(c); if (c.a >= 1) break; }
    }
    let base = {r: 255, g: 255, b: 255};
    for (let i = layers.length - 1; i >= 0; i--) { const c = layers[i]; base = {r: c.r * c.a + base.r * (1 - c.a), g: c.g * c.a + base.g * (1 - c.a), b: c.b * c.a + base.b * (1 - c.a)}; }
    return base;
  };
  const contrast = [];
  let checked = 0;
  const walker = document.body ? document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT) : null;
  const seen = new Set();
  while (walker && walker.nextNode() && checked < 2000) {
    const n = walker.currentNode;
    if (!n.textContent.trim()) continue;
    const e = n.parentElement;
    if (!e || seen.has(e) || !visible(e)) continue;
    seen.add(e);
    checked++;
    const cs = getComputedStyle(e);
    const fg = parse(cs.color);
    const bg = background(e);
    if (!fg || !bg) continue;
    const fgc = {r: fg.r * fg.a + bg.r * (1 - fg.a), g: fg.g * fg.a + bg.g * (1 - fg.a), b: fg.b * fg.a + bg.b * (1 - fg.a)};
    const l1 = lum(fgc), l2 = lum(bg);
    const ratio = (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
    const size = parseFloat(cs.fontSize), bold = +cs.fontWeight >= 700;
    const need = size >= 24 || (bold && size >= 18.66) ? 3 : 4.5;
    if (ratio < need) contrast.push({element: describe(e), ratio: Math.round(ratio * 100) / 100, required: need, color: cs.color, background: "rgb(" + [bg.r, bg.g, bg.b].map(Math.round).join(",") + ")"});
  }
  contrast.sort((a, b) => a.ratio - b.ratio);
  const doc = [];
  if (!document.documentElement.getAttribute("lang")) doc.push("<html> has no lang attribute");
  if (!document.title.trim()) doc.push("the page has no <title>");
  if (!document.querySelector('meta[name="viewport"]')) doc.push("no <meta name=viewport>: mobile browsers will render a zoomed-out desktop page");
  const ids = {};
  for (const e of document.querySelectorAll("[id]")) ids[e.id] = (ids[e.id] || 0) + 1;
  const dup = Object.keys(ids).filter(k => ids[k] > 1).slice(0, 5);
  if (dup.length) doc.push("duplicate id values: " + dup.join(", "));
  let last = 0;
  for (const h of document.querySelectorAll("h1,h2,h3,h4,h5,h6")) { const l = +h.tagName[1]; if (last && l > last + 1) { doc.push("heading level skips from h" + last + " to h" + l + " at " + describe(h)); break; } last = l; }
  return {overflow: {documentWidth: docWidth, viewportWidth: vw, elements: overflow}, contrast: contrast.slice(0, 10), contrastCount: contrast.length, document: doc};
})()`

// Overflow is a horizontal overflow finding.
type Overflow struct {
	DocumentWidth int `json:"documentWidth"`
	ViewportWidth int `json:"viewportWidth"`
	Elements      []struct {
		Element string `json:"element"`
		Right   int    `json:"right"`
		Width   int    `json:"width"`
	} `json:"elements"`
}

// ContrastIssue is text below the WCAG AA contrast ratio.
type ContrastIssue struct {
	Element    string  `json:"element"`
	Ratio      float64 `json:"ratio"`
	Required   float64 `json:"required"`
	Color      string  `json:"color"`
	Background string  `json:"background"`
}

// ViewportReport is what check_page found at one viewport.
type ViewportReport struct {
	Viewport       string          `json:"viewport"`
	Width          int             `json:"width"`
	Height         int             `json:"height"`
	ConsoleErrors  []LogEntry      `json:"consoleErrors,omitempty"`
	Exceptions     []LogEntry      `json:"exceptions,omitempty"`
	FailedRequests []Request       `json:"failedRequests,omitempty"`
	Overflow       *Overflow       `json:"overflow,omitempty"`
	Contrast       []ContrastIssue `json:"contrast,omitempty"`
	ContrastCount  int             `json:"contrastCount,omitempty"`
	Accessibility  []string        `json:"accessibility,omitempty"`
	Screenshot     []byte          `json:"-"`
	// FinalURL is where the load ended, Status its HTTP status, and
	// Verdict what it got (see Judge): a redirect to a sign-in page or a
	// bot check is audited like any page, so the report says so.
	FinalURL      string  `json:"finalUrl,omitempty"`
	Status        int     `json:"status,omitempty"`
	Verdict       Verdict `json:"verdict,omitempty"`
	VerdictReason string  `json:"verdictReason,omitempty"`
	LoadNote      string  `json:"loadNote,omitempty"`
}

// Issues counts the problems in a report.
func (r ViewportReport) Issues() int {
	n := len(r.ConsoleErrors) + len(r.Exceptions) + len(r.FailedRequests) + r.ContrastCount + len(r.Accessibility)
	if r.Overflow != nil {
		n++
	}
	return n
}

// CheckOptions configure CheckPage.
type CheckOptions struct {
	// InTab checks in the given tab, with its cookies and storage, instead
	// of a throwaway browser context.
	InTab      bool
	URL        string // load this first; empty reloads the current page
	Viewports  []Viewport
	Screenshot bool
	Timeout    time.Duration
}

// CheckPage loads the page at each viewport and reports console errors,
// uncaught exceptions, failed requests, horizontal overflow, low-contrast text
// and basic accessibility issues, with a JPEG screenshot per viewport.
func (b *Browser) CheckPage(ctx context.Context, tabID string, o CheckOptions) ([]ViewportReport, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return nil, err
	}
	if o.Timeout <= 0 {
		o.Timeout = 30 * time.Second
	}
	target := o.URL
	if target == "" {
		b.mu.Lock()
		target = tab.URL
		b.mu.Unlock()
	}
	copyNote := ""
	if !o.InTab {
		// A page heavy enough to crash its renderer takes only this
		// throwaway context's tab with it, not the agent's.
		scratch, scratchContext, dispose, err := b.scratchTab(ctx)
		if err != nil {
			return nil, fmt.Errorf("open a throwaway context for the check (pass inTab to check in the current tab): %w", err)
		}
		defer dispose()
		// The check sees the page as the tab does: signed in, with the
		// tab's cookies and, for the same site, its local storage.
		if err := b.copySignIn(ctx, tab, scratch, scratchContext, target); err != nil {
			copyNote = fmt.Sprintf("the tab's sign-in could not be copied (%v), so this checks the page signed out; pass inTab to check in the tab itself", err)
		}
		tab = scratch
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = b.emulate(cctx, tab, nil)
	}()
	reports := make([]ViewportReport, 0, len(o.Viewports))
	for _, v := range o.Viewports {
		if err := b.emulate(ctx, tab, &v); err != nil {
			return nil, err
		}
		mark := b.Mark()
		note, err := b.Navigate(ctx, tab.ID, target, o.Timeout)
		if err != nil {
			return nil, err
		}
		b.networkIdle(ctx, tab, 5*time.Second)
		time.Sleep(300 * time.Millisecond)
		rep := ViewportReport{Viewport: v.Name, Width: v.Width, Height: v.Height, LoadNote: note}
		if copyNote != "" {
			rep.LoadNote = strings.TrimSpace(copyNote + "; " + note)
		}
		if sig, err := b.Signals(ctx, tab.ID, target); err == nil {
			rep.FinalURL, rep.Status = sig.URL, sig.Doc.Status
			rep.Verdict, rep.VerdictReason = Judge(sig)
		}
		errs, _ := b.Logs(mark, map[string]bool{"error": true, "exception": true}, 20)
		for _, e := range errs {
			if e.Tab != tab.ID {
				continue
			}
			if e.Level == "exception" {
				rep.Exceptions = append(rep.Exceptions, e)
			} else if e.Source != "network" {
				rep.ConsoleErrors = append(rep.ConsoleErrors, e)
			}
		}
		rep.FailedRequests, _ = b.Requests(NetworkFilter{After: mark, Tab: tab.ID, FailedOnly: true, Limit: 20})
		var audit struct {
			Overflow      Overflow        `json:"overflow"`
			Contrast      []ContrastIssue `json:"contrast"`
			ContrastCount int             `json:"contrastCount"`
			Document      []string        `json:"document"`
		}
		if err := b.eval(ctx, tab, pageAuditJS, &audit); err != nil {
			return nil, fmt.Errorf("page audit: %w", err)
		}
		if audit.Overflow.DocumentWidth > audit.Overflow.ViewportWidth+1 {
			rep.Overflow = &audit.Overflow
		}
		rep.Contrast, rep.ContrastCount = audit.Contrast, audit.ContrastCount
		rep.Accessibility = audit.Document
		if _, issues, err := b.Snapshot(ctx, tab.ID, SnapshotOptions{MaxChars: 1}); err == nil {
			for i, is := range issues {
				if i == 15 {
					rep.Accessibility = append(rep.Accessibility, fmt.Sprintf("… and %d more unlabelled elements", len(issues)-15))
					break
				}
				rep.Accessibility = append(rep.Accessibility, fmt.Sprintf("%s [ref=%s] %s", is.Role, is.Ref, is.Problem))
			}
		}
		if o.Screenshot {
			if rep.Screenshot, err = b.screenshot(ctx, tab, ScreenshotOptions{Format: "jpeg", Quality: 60}); err != nil {
				return nil, err
			}
		}
		reports = append(reports, rep)
	}
	return reports, nil
}

// copySignIn copies the cookies of from's browser context into the scratch
// context, and from's local storage into the scratch tab when target is on
// from's origin, so a check sees the page as the agent's tab does.
func (b *Browser) copySignIn(ctx context.Context, from, to *Tab, scratchContext, target string) error {
	var info struct {
		TargetInfo struct {
			BrowserContextID string `json:"browserContextId"`
		} `json:"targetInfo"`
	}
	if err := b.c.call(ctx, "", "Target.getTargetInfo", map[string]any{"targetId": from.TargetID}, &info); err != nil {
		return fmt.Errorf("read the tab's context: %w", err)
	}
	var got struct {
		Cookies []map[string]any `json:"cookies"`
	}
	params := map[string]any{}
	if id := info.TargetInfo.BrowserContextID; id != "" {
		params["browserContextId"] = id
	}
	if err := b.c.call(ctx, "", "Storage.getCookies", params, &got); err != nil {
		return fmt.Errorf("read cookies: %w", err)
	}
	if len(got.Cookies) > 0 {
		set := make([]map[string]any, 0, len(got.Cookies))
		for _, c := range got.Cookies {
			p := map[string]any{}
			for _, k := range []string{"name", "value", "domain", "path", "secure", "httpOnly", "sameSite", "priority", "sourceScheme", "sourcePort", "partitionKey"} {
				if v, ok := c[k]; ok && v != nil {
					p[k] = v
				}
			}
			if session, _ := c["session"].(bool); !session {
				p["expires"] = c["expires"]
			}
			set = append(set, p)
		}
		if err := b.c.call(ctx, "", "Storage.setCookies", map[string]any{"cookies": set, "browserContextId": scratchContext}, nil); err != nil {
			return fmt.Errorf("copy cookies: %w", err)
		}
	}
	b.mu.Lock()
	fromURL := from.URL
	b.mu.Unlock()
	src, err1 := url.Parse(fromURL)
	dst, err2 := url.Parse(target)
	if err1 != nil || err2 != nil || src.Host == "" || !strings.EqualFold(src.Scheme+"://"+src.Host, dst.Scheme+"://"+dst.Host) {
		return nil
	}
	var storage string
	if err := b.eval(ctx, from, `JSON.stringify(Object.entries(localStorage))`, &storage); err != nil {
		return fmt.Errorf("read local storage: %w", err)
	}
	if storage == "[]" || storage == "" {
		return nil
	}
	origin, _ := json.Marshal(src.Scheme + "://" + src.Host)
	script := fmt.Sprintf(`if (location.origin === %s) { try { for (const [k, v] of %s) localStorage.setItem(k, v) } catch (e) {} }`, origin, storage)
	if err := b.c.call(ctx, to.session, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": script}, nil); err != nil {
		return fmt.Errorf("copy local storage: %w", err)
	}
	return nil
}

// scratchTab opens a tab in a new browser context: its own cookies, storage
// and renderer process. It returns the context's id; dispose closes both.
func (b *Browser) scratchTab(ctx context.Context) (*Tab, string, func(), error) {
	var bc struct {
		BrowserContextID string `json:"browserContextId"`
	}
	if err := b.c.call(ctx, "", "Target.createBrowserContext", map[string]any{}, &bc); err != nil {
		return nil, "", nil, err
	}
	disposeContext := func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = b.c.call(cctx, "", "Target.disposeBrowserContext", map[string]any{"browserContextId": bc.BrowserContextID}, nil)
	}
	var r struct {
		TargetID string `json:"targetId"`
	}
	if err := b.c.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank", "browserContextId": bc.BrowserContextID}, &r); err != nil {
		disposeContext()
		return nil, "", nil, err
	}
	dispose := func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = b.c.call(cctx, "", "Target.closeTarget", map[string]any{"targetId": r.TargetID}, nil)
		b.mu.Lock()
		b.removeTab(r.TargetID)
		b.mu.Unlock()
		disposeContext()
	}
	if err := b.attach(ctx, targetInfo{TargetID: r.TargetID, Type: "page", URL: "about:blank", created: true}); err != nil {
		dispose()
		return nil, "", nil, err
	}
	// Target.targetCreated may have started the attach first; wait for it.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		b.mu.Lock()
		var tab *Tab
		for _, t := range b.tabs {
			if t.TargetID == r.TargetID {
				tab = t
			}
		}
		b.mu.Unlock()
		if tab != nil {
			return tab, bc.BrowserContextID, dispose, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			dispose()
			return nil, "", nil, fmt.Errorf("the throwaway tab did not attach")
		}
	}
}

// Capture loads url at a viewport and returns a PNG of it (full page when
// fullPage), for visual baselines. With mask, form fields are painted over.
func (b *Browser) Capture(ctx context.Context, tabID, url string, v Viewport, fullPage, mask bool) ([]byte, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return nil, err
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = b.emulate(cctx, tab, nil)
	}()
	if err := b.emulate(ctx, tab, &v); err != nil {
		return nil, err
	}
	if url == "" {
		b.mu.Lock()
		url = tab.URL
		b.mu.Unlock()
	}
	if _, err := b.Navigate(ctx, tab.ID, url, 30*time.Second); err != nil {
		return nil, err
	}
	b.networkIdle(ctx, tab, 5*time.Second)
	// Freeze animations and the caret so repeated captures compare equal.
	_ = b.eval(ctx, tab, `(() => { const s = document.createElement("style"); s.textContent = "*,*::before,*::after{animation:none!important;transition:none!important;caret-color:transparent!important}"; document.documentElement.appendChild(s); return document.fonts ? document.fonts.ready.then(() => true) : true; })()`, nil)
	time.Sleep(200 * time.Millisecond)
	return b.screenshot(ctx, tab, ScreenshotOptions{FullPage: fullPage, Format: "png", Mask: mask})
}

// Metrics are a page load's performance measurements in milliseconds (CLS is
// unitless).
type Metrics struct {
	TTFB              float64 `json:"ttfbMs"`
	FCP               float64 `json:"fcpMs,omitempty"`
	LCP               float64 `json:"lcpMs,omitempty"`
	CLS               float64 `json:"cls"`
	DOMContentLoaded  float64 `json:"domContentLoadedMs"`
	Load              float64 `json:"loadMs"`
	LongTasks         int     `json:"longTasks"`
	LongestTask       float64 `json:"longestTaskMs,omitempty"`
	TotalBlockingTime float64 `json:"totalBlockingTimeMs"`
	Requests          int     `json:"requests"`
	TransferBytes     int64   `json:"transferBytes"`
	FailedRequests    int     `json:"failedRequests"`
}

const metricsJS = `new Promise((resolve) => {
  const out = {lcp: 0, cls: 0, long: []};
  const nav = performance.getEntriesByType("navigation")[0];
  const fcp = performance.getEntriesByName("first-contentful-paint")[0];
  const obs = [];
  const watch = (type, fn) => { try { const o = new PerformanceObserver((l) => l.getEntries().forEach(fn)); o.observe({type, buffered: true}); obs.push(o); } catch (e) {} };
  watch("largest-contentful-paint", (e) => { out.lcp = Math.max(out.lcp, e.renderTime || e.loadTime || e.startTime); });
  let win = 0, winStart = 0, prev = 0;
  watch("layout-shift", (e) => {
    if (e.hadRecentInput) return;
    if (win && (e.startTime - prev > 1000 || e.startTime - winStart > 5000)) { out.cls = Math.max(out.cls, win); win = 0; }
    if (!win) winStart = e.startTime;
    win += e.value; prev = e.startTime; out.cls = Math.max(out.cls, win);
  });
  watch("longtask", (e) => { out.long.push(e.duration); });
  setTimeout(() => {
    obs.forEach((o) => o.disconnect());
    resolve({
      ttfb: nav ? nav.responseStart - nav.startTime : 0,
      dcl: nav ? nav.domContentLoadedEventEnd - nav.startTime : 0,
      load: nav ? nav.loadEventEnd - nav.startTime : 0,
      fcp: fcp ? fcp.startTime : 0, lcp: out.lcp, cls: out.cls, long: out.long,
    });
  }, 100);
})`

// Trace loads url (or reloads), waits for the network to settle and returns
// the page's performance metrics and the requests made during the load.
func (b *Browser) Trace(ctx context.Context, tabID, url string, settle time.Duration) (Metrics, []Request, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return Metrics{}, nil, err
	}
	if url == "" {
		url = "reload"
	}
	mark := b.Mark()
	if _, err := b.Navigate(ctx, tab.ID, url, 30*time.Second); err != nil {
		return Metrics{}, nil, err
	}
	b.networkIdle(ctx, tab, settle)
	var raw struct {
		TTFB, DCL, Load, FCP, LCP, CLS float64
		Long                           []float64
	}
	var v json.RawMessage
	if err := b.eval(ctx, tab, metricsJS, &v); err != nil {
		return Metrics{}, nil, err
	}
	if err := json.Unmarshal(v, &raw); err != nil {
		return Metrics{}, nil, err
	}
	m := Metrics{TTFB: round(raw.TTFB), FCP: round(raw.FCP), LCP: round(raw.LCP), CLS: float64(int(raw.CLS*1000)) / 1000,
		DOMContentLoaded: round(raw.DCL), Load: round(raw.Load), LongTasks: len(raw.Long)}
	for _, d := range raw.Long {
		m.LongestTask = max(m.LongestTask, round(d))
		m.TotalBlockingTime += max(0, d-50)
	}
	m.TotalBlockingTime = round(m.TotalBlockingTime)
	reqs, _ := b.Requests(NetworkFilter{After: mark, Tab: tab.ID})
	for _, r := range reqs {
		m.Requests++
		m.TransferBytes += r.Bytes
		if r.Failed() {
			m.FailedRequests++
		}
	}
	return m, reqs, nil
}

func round(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }
