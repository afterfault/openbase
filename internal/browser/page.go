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

// markdownJS converts the page (or one element) to compact Markdown. Hidden
// elements, scripts and styles are skipped.
const markdownJS = `function(asText) {
  const root = this && this.nodeType === 1 ? this : document.body;
  if (!root) return "";
  if (asText) return root.innerText || "";
  const skip = new Set(["SCRIPT","STYLE","NOSCRIPT","TEMPLATE","SVG","CANVAS","IFRAME","HEAD"]);
  const out = [];
  const inline = (el) => {
    let s = "";
    for (const n of el.childNodes) {
      if (n.nodeType === 3) s += n.textContent.replace(/\s+/g, " ");
      else if (n.nodeType === 1) s += node(n, true);
    }
    return s;
  };
  const hidden = (el) => { const cs = getComputedStyle(el); return cs.display === "none" || cs.visibility === "hidden"; };
  const node = (el, inl) => {
    if (skip.has(el.tagName) || hidden(el)) return "";
    const t = el.tagName;
    if (/^H[1-6]$/.test(t)) { out.push("\n" + "#".repeat(+t[1]) + " " + inline(el).trim() + "\n"); return ""; }
    if (t === "A") { const txt = inline(el).trim(); const h = el.getAttribute("href"); return h && txt ? "[" + txt + "](" + el.href + ")" : txt; }
    if (t === "IMG") { const a = el.getAttribute("alt"); return a ? "![" + a + "]" : ""; }
    if (t === "BR") return "\n";
    if (t === "STRONG" || t === "B") { const x = inline(el).trim(); return x ? "**" + x + "**" : ""; }
    if (t === "EM" || t === "I") { const x = inline(el).trim(); return x ? "_" + x + "_" : ""; }
    if (t === "CODE" && inl) return "\x60" + el.textContent + "\x60";
    if (t === "INPUT" || t === "TEXTAREA" || t === "SELECT") { const l = el.getAttribute("aria-label") || el.getAttribute("placeholder") || el.name || el.type; return "[" + (el.type || t.toLowerCase()) + ": " + l + (el.value ? " = " + (el.type === "password" ? "[hidden]" : el.value) : "") + "]"; }
    if (t === "BUTTON") return "[button: " + inline(el).trim() + "]";
    if (inl && getComputedStyle(el).display.startsWith("inline")) return inline(el);
    if (t === "PRE") { out.push("\n\x60\x60\x60\n" + el.innerText + "\n\x60\x60\x60\n"); return ""; }
    if (t === "LI") { out.push("- " + inline(el).trim()); return ""; }
    if (t === "TR") { out.push("| " + [...el.cells].map(c => c.innerText.trim().replace(/\s+/g, " ")).join(" | ") + " |"); return ""; }
    let hasBlock = false;
    for (const c of el.children) { const d = getComputedStyle(c).display; if (!d.startsWith("inline") && d !== "none") { hasBlock = true; break; } }
    if (!hasBlock) { const x = inline(el).trim(); if (x) out.push(x + (t === "P" ? "\n" : "")); return ""; }
    for (const n of el.childNodes) {
      if (n.nodeType === 3) { const x = n.textContent.trim(); if (x) out.push(x); }
      else if (n.nodeType === 1) { const x = node(n, false); if (x && x.trim()) out.push(x.trim()); }
    }
    return "";
  };
  node(root, false);
  return out.join("\n").replace(/\n{3,}/g, "\n\n").trim();
}`

// Extract returns the page's (or target's) visible text or Markdown, cut to
// maxChars.
func (b *Browser) Extract(ctx context.Context, tabID string, t Target, markdown bool, maxChars int) (string, bool, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return "", false, err
	}
	var s string
	if t.Ref != "" || t.Selector != "" {
		id, err := b.node(ctx, tab, t)
		if err != nil {
			return "", false, err
		}
		if err := b.callOn(ctx, tab, id, markdownJS, []any{!markdown}, &s); err != nil {
			return "", false, staleError(t, err)
		}
	} else if err := b.eval(ctx, tab, "("+markdownJS+").call(null, "+fmt.Sprint(!markdown)+")", &s); err != nil {
		return "", false, err
	}
	if maxChars > 0 && len(s) > maxChars {
		return s[:maxChars], true, nil
	}
	return s, false, nil
}

// WaitOptions say what to wait for; the first unmet condition is reported.
type WaitOptions struct {
	Selector     string        // an element matching it is visible
	SelectorGone string        // no visible element matches
	Text         string        // the page text contains it
	TextGone     string        // the page text no longer contains it
	URL          string        // the URL contains it
	NetworkIdle  bool          // no requests for 500 ms
	Delay        time.Duration // fixed wait
	Timeout      time.Duration
}

const visibleJS = `(sel) => { const e = document.querySelector(sel); if (!e) return false; const r = e.getBoundingClientRect(); const cs = getComputedStyle(e); return r.width > 0 && r.height > 0 && cs.visibility !== "hidden"; }`

// Wait waits until every condition holds or the timeout passes.
func (b *Browser) Wait(ctx context.Context, tabID string, o WaitOptions) (string, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return "", err
	}
	if o.Delay > 0 {
		select {
		case <-time.After(o.Delay):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if o.Timeout <= 0 {
		o.Timeout = 10 * time.Second
	}
	deadline := time.Now().Add(o.Timeout)
	start := time.Now()
	for {
		pending, err := b.unmet(ctx, tab, o)
		if err != nil {
			var ee *EvalError
			if errors.As(err, &ee) {
				return "", fmt.Errorf("invalid selector: %w", err)
			}
		}
		if pending == "" && err == nil {
			return fmt.Sprintf("condition met after %s", time.Since(start).Round(10*time.Millisecond)), nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("timed out after %s waiting for %s", o.Timeout, pending)
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

func (b *Browser) unmet(ctx context.Context, tab *Tab, o WaitOptions) (string, error) {
	check := func(expr string) (bool, error) {
		var ok bool
		err := b.eval(ctx, tab, expr, &ok)
		return ok, err
	}
	if o.Selector != "" {
		if ok, err := check("(" + visibleJS + ")(" + jsString(o.Selector) + ")"); !ok || err != nil {
			return "selector " + jsString(o.Selector) + " to be visible", err
		}
	}
	if o.SelectorGone != "" {
		if ok, err := check("!(" + visibleJS + ")(" + jsString(o.SelectorGone) + ")"); !ok || err != nil {
			return "selector " + jsString(o.SelectorGone) + " to disappear", err
		}
	}
	if o.Text != "" {
		if ok, err := check("(document.body ? document.body.innerText : '').includes(" + jsString(o.Text) + ")"); !ok || err != nil {
			return "text " + jsString(o.Text), err
		}
	}
	if o.TextGone != "" {
		if ok, err := check("!(document.body ? document.body.innerText : '').includes(" + jsString(o.TextGone) + ")"); !ok || err != nil {
			return "text " + jsString(o.TextGone) + " to disappear", err
		}
	}
	if o.URL != "" {
		b.mu.Lock()
		u := tab.URL
		b.mu.Unlock()
		if !strings.Contains(u, o.URL) {
			return "URL containing " + jsString(o.URL) + " (now " + u + ")", nil
		}
	}
	if o.NetworkIdle {
		b.mu.Lock()
		idle := len(tab.inflight) == 0 && time.Since(tab.idleSince) >= 500*time.Millisecond
		n := len(tab.inflight)
		b.mu.Unlock()
		if !idle {
			return fmt.Sprintf("network idle (%d requests in flight)", n), nil
		}
	}
	return "", nil
}

// networkIdle waits up to timeout for 500 ms without requests.
func (b *Browser) networkIdle(ctx context.Context, tab *Tab, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		b.mu.Lock()
		idle := len(tab.inflight) == 0 && time.Since(tab.idleSince) >= 500*time.Millisecond
		b.mu.Unlock()
		if idle {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}
