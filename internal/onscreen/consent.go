// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package onscreen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"slices"
	"strings"
	"time"
)

// ConsentDomain is one site a consent page offers.
type ConsentDomain struct {
	Domain string `json:"domain"`
	// Cookies is how many unexpired cookies the site has; Unreadable how
	// many of them cannot be read here, and Why says why.
	Cookies    int    `json:"cookies"`
	Unreadable int    `json:"unreadable"`
	Why        string `json:"why,omitempty"`
	// Checked starts the site ticked: the agent asked for it.
	Checked bool `json:"-"`
}

// ConsentRequest is what a consent page asks.
type ConsentRequest struct {
	// Browser is the person's browser ("Chrome"); Source its profile
	// directory.
	Browser, Source string
	// Target is where the cookies would go.
	Target  string
	Domains []ConsentDomain
	// Notes are said on the page under the list.
	Notes   []string
	Timeout time.Duration
	// TestClick "deny" clicks Deny once the page shows.
	TestClick string
}

// ConsentAnswer is the person's answer.
type ConsentAnswer struct {
	Allowed bool
	// Domains are the sites the person ticked, a subset of those offered.
	Domains []string
	// How is "allow", "deny", "timeout" or "closed".
	How string
}

// TestAllowClick lets TestClick "allow" click Allow. Only a test in this
// process can set it: no flag, setting or request reaches it.
var TestAllowClick bool

// Consent shows the consent page and waits for Allow or Deny. Deny, closing
// the window and the timeout all refuse.
func (w *Window) Consent(ctx context.Context, req ConsentRequest) (ConsentAnswer, error) {
	calls := make(chan string, 4)
	off, err := w.b.Expose(ctx, w.tab, "__openbaseConsent", "", calls)
	if err != nil {
		return ConsentAnswer{}, err
	}
	defer off()
	if err := w.b.SetContent(ctx, w.tab, consentPage(req)); err != nil {
		return ConsentAnswer{}, fmt.Errorf("show the consent page: %w", err)
	}
	_ = w.b.BringToFront(ctx, w.tab)
	switch click, delay := testClick(req.TestClick); {
	case click == "deny" || click == "allow" && TestAllowClick:
		go func() {
			if !pause(ctx, delay) {
				return
			}
			if err := w.clickButton(ctx, click); err != nil {
				select {
				case calls <- "test-click-failed: " + err.Error():
				default:
				}
			}
		}()
	case click != "":
		return ConsentAnswer{}, fmt.Errorf("OPENBASE_TEST_CLICK=%s: a consent page can only be denied this way", req.TestClick)
	}
	offered := map[string]bool{}
	for _, d := range req.Domains {
		offered[d.Domain] = true
	}
	timeout := time.NewTimer(req.Timeout)
	defer timeout.Stop()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case p := <-calls:
			if strings.HasPrefix(p, "test-click-failed: ") {
				return ConsentAnswer{}, errors.New(strings.TrimPrefix(p, "test-click-failed: "))
			}
			var v struct {
				Allow   bool     `json:"allow"`
				Domains []string `json:"domains"`
			}
			if json.Unmarshal([]byte(p), &v) != nil {
				continue
			}
			if !v.Allow {
				return ConsentAnswer{How: "deny"}, nil
			}
			var picked []string
			for _, d := range v.Domains {
				if offered[d] && !slices.Contains(picked, d) {
					picked = append(picked, d)
				}
			}
			if len(picked) == 0 {
				continue
			}
			return ConsentAnswer{Allowed: true, Domains: picked, How: "allow"}, nil
		case <-timeout.C:
			return ConsentAnswer{How: "timeout"}, nil
		case <-ctx.Done():
			return ConsentAnswer{How: "timeout"}, ctx.Err()
		case <-tick.C:
			if tabs, _ := w.b.Tabs(); len(tabs) == 0 || !w.b.Alive() {
				return ConsentAnswer{How: "closed"}, nil
			}
		}
	}
}

// clickButton clicks one of the page's buttons where it is drawn.
func (w *Window) clickButton(ctx context.Context, id string) error {
	for try := 0; try < 100; try++ {
		raw, err := w.b.Evaluate(ctx, w.tab, `(() => { const b = document.getElementById("`+id+`"); if (!b) return null; const r = b.getBoundingClientRect(); return r.width ? {x: r.left + r.width / 2, y: r.top + r.height / 2} : null; })()`)
		var p *struct{ X, Y float64 }
		if err == nil && json.Unmarshal(raw, &p) == nil && p != nil {
			return w.b.ClickAt(ctx, w.tab, p.X, p.Y)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return fmt.Errorf("the %s button did not show", id)
}

// consentPage is the page's HTML. Every value from the person's browser
// (site names) is escaped.
func consentPage(req ConsentRequest) string {
	var rows strings.Builder
	for _, d := range req.Domains {
		checked := ""
		if d.Checked {
			checked = " checked"
		}
		count := fmt.Sprintf("%d cookie%s", d.Cookies, map[bool]string{true: "", false: "s"}[d.Cookies == 1])
		if d.Unreadable > 0 {
			count += fmt.Sprintf(", %d cannot be read here (%s)", d.Unreadable, html.EscapeString(d.Why))
		}
		fmt.Fprintf(&rows, `<label class="row"><input type="checkbox" value="%s"%s><span class="d">%s</span><span class="n">%s</span></label>`,
			html.EscapeString(d.Domain), checked, html.EscapeString(d.Domain), count)
	}
	if len(req.Domains) == 0 {
		rows.WriteString(`<p class="n">No cookies for these sites in this profile.</p>`)
	}
	var notes strings.Builder
	for _, n := range req.Notes {
		fmt.Fprintf(&notes, "<p class=\"note\">%s</p>", html.EscapeString(n))
	}
	return `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>OpenBase: allow a cookie import?</title>
<style>
:root { color-scheme: light; }
body { margin: 0; background: #f4f4f2; color: #1b1b1a; font: 15px/1.5 system-ui, -apple-system, "Segoe UI", sans-serif; }
main { max-width: 640px; margin: 48px auto; padding: 32px; background: #fff; border-radius: 8px; }
h1 { font-size: 21px; margin: 0 0 8px; }
p { margin: 0 0 12px; }
dl { display: grid; grid-template-columns: max-content 1fr; gap: 4px 16px; margin: 16px 0 20px; }
dt { color: #6b6b66; } dd { margin: 0; overflow-wrap: anywhere; }
.list { border-top: 1px solid #e6e6e2; margin-bottom: 16px; max-height: 320px; overflow: auto; }
.row { display: grid; grid-template-columns: 24px 1fr auto; gap: 8px; padding: 8px 0; border-bottom: 1px solid #e6e6e2; align-items: center; }
.d { font-weight: 600; overflow-wrap: anywhere; } .n { color: #6b6b66; font-size: 13px; }
.note { color: #6b6b66; font-size: 13px; }
.buttons { display: flex; gap: 12px; margin-top: 20px; }
button { font: 600 15px system-ui, -apple-system, "Segoe UI", sans-serif; border: 0; border-radius: 6px; padding: 10px 20px; cursor: pointer; }
#allow { background: #1f4fd1; color: #fff; } #allow:disabled { background: #a9b6dc; cursor: default; }
#deny { background: #e6e6e2; color: #1b1b1a; }
</style></head><body><main>
<h1>Allow an agent to use your ` + html.EscapeString(req.Browser) + ` sign-ins?</h1>
<p>An agent asked OpenBase to copy cookies from your browser into its own browser session, so it can use these sites as you. Nothing is copied unless you click Allow, and only for the sites you tick.</p>
<dl><dt>From</dt><dd>` + html.EscapeString(req.Browser) + `, profile ` + html.EscapeString(req.Source) + `</dd>
<dt>To</dt><dd>` + html.EscapeString(req.Target) + `</dd></dl>
<div class="list">` + rows.String() + `</div>` + notes.String() + `
<p class="note">The cookies stay on this computer: OpenBase writes them only into the agent's session named above. This page closes by itself if you do not answer.</p>
<div class="buttons"><button id="allow" type="button">Allow</button><button id="deny" type="button">Deny</button></div>
</main><script>
const boxes = () => Array.from(document.querySelectorAll("input[type=checkbox]"));
const allow = document.getElementById("allow");
const sync = () => { allow.disabled = !boxes().some(b => b.checked); };
boxes().forEach(b => b.addEventListener("change", sync)); sync();
allow.addEventListener("click", e => { if (!e.isTrusted || allow.disabled) return; __openbaseConsent(JSON.stringify({allow: true, domains: boxes().filter(b => b.checked).map(b => b.value)})); document.body.textContent = "Allowed. You can close this window."; });
document.getElementById("deny").addEventListener("click", e => { if (!e.isTrusted) return; __openbaseConsent(JSON.stringify({allow: false})); document.body.textContent = "Denied. Nothing was copied."; });
</script></body></html>`
}
