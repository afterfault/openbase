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
// elements, scripts and styles are skipped. With main, page chrome is too:
// nav and search, plus the page's header, footer and asides and their ARIA
// roles (inside an article or main they are content, such as a callout); the
// whole page then starts at its main element when it has one. Tables with
// header cells become Markdown tables, and rows of other tables keep their
// cell boundaries (| a | b |). Layout tables (role presentation or none, or a
// table holding tables, such as Hacker News's) are read row by row, each row
// one line, not squashed into one cell.
const markdownJS = `function(asText, main) {
  const chrome = (el) => {
    const t = el.tagName, role = el.getAttribute("role");
    if (t === "NAV" || ["navigation", "search"].includes(role)) return true;
    const edge = t === "HEADER" || t === "FOOTER" || t === "ASIDE" || ["banner", "contentinfo", "complementary"].includes(role);
    return edge && !(el.parentElement && el.parentElement.closest("article, main, [role=main]"));
  };
  let root = this && this.nodeType === 1 ? this : null;
  if (!root && main) { const m = document.querySelector("main, [role=main]"); if (m && m.innerText.trim()) root = m; }
  if (!root) root = document.body;
  if (!root) return "";
  if (asText) {
    if (!main) return root.innerText || "";
    const text = (el) => {
      if (el !== root && chrome(el)) return "";
      if (["SCRIPT", "STYLE", "NOSCRIPT", "TEMPLATE"].includes(el.tagName) || getComputedStyle(el).display === "none") return "";
      if (!el.querySelector("nav, aside, header, footer, [role]")) return el.innerText || "";
      return [...el.childNodes].map(n => n.nodeType === 3 ? n.textContent.trim() : n.nodeType === 1 ? text(n) : "").filter(x => x.trim()).join("\n");
    };
    return text(root);
  }
  const layout = (tbl) => { const r = tbl.getAttribute("role"); return r === "presentation" || r === "none" || !!tbl.querySelector("table"); };
  const ruled = new Set();
  const skip = new Set(["SCRIPT","STYLE","NOSCRIPT","TEMPLATE","SVG","CANVAS","IFRAME","HEAD"]);
  const out = [];
  const inline = (el) => {
    let s = "";
    for (const n of el.childNodes) {
      if (n.nodeType === 3) s += n.textContent.replace(/\s+/g, " ");
      else if (n.nodeType === 1) {
        // A block in a cell, heading, link or list item is part of it: take
        // back what it wrote, so the text stays where it is on the page.
        const at = out.length, x = node(n, true), blocks = out.splice(at);
        s += blocks.length ? "\n" + blocks.join("\n") + "\n" + x : x;
      }
    }
    return s;
  };
  const hidden = (el) => { const cs = getComputedStyle(el); return cs.display === "none" || cs.visibility === "hidden"; };
  const node = (el, inl) => {
    if (skip.has(el.tagName) || hidden(el)) return "";
    if (main && el !== root && chrome(el)) return "";
    const t = el.tagName;
    if (/^H[1-6]$/.test(t)) { const x = inline(el).trim().replace(/\s+/g, " "); if (x) out.push("\n" + "#".repeat(+t[1]) + " " + x + "\n"); return ""; }
    if (t === "A") { const txt = inline(el).trim().replace(/^#+ /, "").replace(/\s+/g, " "); const h = el.getAttribute("href"); return h && txt ? "[" + txt + "](" + el.href + ")" : txt; }
    if (t === "IMG") { const a = el.getAttribute("alt"); return a ? "![" + a + "]" : ""; }
    if (t === "BR") return "\n";
    if (t === "STRONG" || t === "B") { const x = inline(el).trim(); return x ? "**" + x + "**" : ""; }
    if (t === "EM" || t === "I") { const x = inline(el).trim(); return x ? "_" + x + "_" : ""; }
    if (t === "CODE" && inl) return "\x60" + el.textContent + "\x60";
    if (t === "INPUT" || t === "TEXTAREA" || t === "SELECT") { const l = el.getAttribute("aria-label") || el.getAttribute("placeholder") || el.name || el.type; return "[" + (el.type || t.toLowerCase()) + ": " + l + (el.value ? " = " + (el.type === "password" ? "[hidden]" : el.value) : "") + "]"; }
    if (t === "BUTTON") return "[button: " + inline(el).trim().replace(/\s+/g, " ") + "]";
    if (inl && getComputedStyle(el).display.startsWith("inline")) return inline(el);
    if (t === "PRE") { out.push("\n\x60\x60\x60\n" + el.innerText + "\n\x60\x60\x60\n"); return ""; }
    if (t === "LI") { out.push("- " + inline(el).trim()); return ""; }
    if (t === "TR") {
      if (el.querySelector("table")) { for (const c of el.cells) node(c, false); return ""; }
      const cells = [...el.cells].map(c => inline(c).trim().replace(/\s+/g, " "));
      const tbl = el.closest("table");
      if (tbl && !layout(tbl) && !tbl.querySelector("th") && cells.length > 1) { out.push("| " + cells.join(" | ") + " |"); return ""; }
      if (tbl && !layout(tbl) && tbl.querySelector("th")) {
        out.push("| " + cells.join(" | ") + " |");
        if (!ruled.has(tbl)) { ruled.add(tbl); out.push("|" + cells.map(() => " --- ").join("|") + "|"); }
        return "";
      }
      const x = cells.filter(Boolean).join(" ");
      if (x) out.push(x);
      return "";
    }
    let hasBlock = false;
    for (const c of el.children) { const d = getComputedStyle(c).display; if (!d.startsWith("inline") && d !== "none") { hasBlock = true; break; } }
    if (!hasBlock) { const x = inline(el).trim(); if (x) out.push(x + (t === "P" ? "\n" : "")); return ""; }
    for (const n of el.childNodes) {
      if (n.nodeType === 3) { const x = n.textContent.trim(); if (x) out.push(x); }
      else if (n.nodeType === 1) { const x = node(n, false); if (x && x.trim()) out.push(x.trim()); }
    }
    return "";
  };
  const own = node(root, false); // a link or button as the root is returned, not written
  if (own && own.trim()) out.push(own.trim());
  return out.join("\n").replace(/\n{3,}/g, "\n\n").trim();
}`

// Extract returns the page's (or target's) visible text or Markdown, cut to
// maxChars.
func (b *Browser) Extract(ctx context.Context, tabID string, t Target, markdown, main bool, maxChars int) (string, bool, error) {
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return "", false, err
	}
	defer b.release(tab)
	var s string
	if t.Ref != "" || t.Selector != "" {
		err := b.retry(ctx, tab, t, func(t Target) error {
			id, err := b.node(ctx, tab, t)
			if err != nil {
				return err
			}
			if err := b.callOn(ctx, tab, id, markdownJS, []any{!markdown, main}, &s); err != nil {
				return staleError(t, err)
			}
			return nil
		})
		if err != nil {
			return "", false, err
		}
	} else if err := b.eval(ctx, tab, "("+markdownJS+").call(null, "+fmt.Sprint(!markdown)+", "+fmt.Sprint(main)+")", &s); err != nil {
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
	Strict       bool          // fail when the network is still busy at the timeout
	Delay        time.Duration // fixed wait
	Timeout      time.Duration
}

// visibleExpr is a JavaScript expression: does an element matching sel
// (CSS or a Playwright-style selector) show on the page?
func visibleExpr(sel string) (string, error) {
	all, err := allExpr(sel)
	if err != nil {
		return "", err
	}
	return "(" + all + ").some(e => { const r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0 && getComputedStyle(e).visibility !== \"hidden\"; })", nil
}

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
	for _, s := range []string{o.Selector, o.SelectorGone} {
		if s == "" {
			continue
		}
		if _, err := compileSelector(s); err != nil {
			return "", err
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
			if strings.HasPrefix(pending, idlePending) && !o.Strict && err == nil {
				// Every other condition holds (network idle is checked
				// last). Pages with long polls or analytics never go idle,
				// so this is not a failure unless the caller asked for it.
				b.mu.Lock()
				open := len(tab.inflight)
				b.mu.Unlock()
				var state string
				_ = b.eval(ctx, tab, "document.readyState", &state)
				return softIdleNote(o.Timeout, open, state), nil
			}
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
		expr, err := visibleExpr(o.Selector)
		if err != nil {
			return "selector " + jsString(o.Selector) + " to be visible", err
		}
		if ok, err := check(expr); !ok || err != nil {
			return "selector " + jsString(o.Selector) + " to be visible", err
		}
	}
	if o.SelectorGone != "" {
		expr, err := visibleExpr(o.SelectorGone)
		if err != nil {
			return "selector " + jsString(o.SelectorGone) + " to disappear", err
		}
		if ok, err := check("!" + expr); !ok || err != nil {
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
			return fmt.Sprintf("%s (%d requests in flight)", idlePending, n), nil
		}
	}
	return "", nil
}

const idlePending = "network idle"

// softIdleNote reports a network that stayed busy for the whole wait.
func softIdleNote(timeout time.Duration, open int, readyState string) string {
	dom := "the page's DOM is loaded"
	if readyState == "loading" {
		dom = "the page's DOM is still loading"
	}
	return fmt.Sprintf("network not idle after %s (%d requests still open); %s. Pass strict: true to make this an error", timeout.Round(time.Second), open, dom)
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
