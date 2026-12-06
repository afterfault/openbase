// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package compile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

// BrowserPage drives a tab of an OpenBase session for a compiled function.
type BrowserPage struct {
	B   *browser.Browser
	Tab string // "" for the active tab
}

// maxAnswer bounds a call's answer a compiled function reads.
const maxAnswer = 4 << 20

// Goto implements Page.
func (p BrowserPage) Goto(ctx context.Context, url string) error {
	_, err := p.B.Navigate(ctx, p.Tab, url, 30*time.Second)
	return err
}

// target implements Page.
func (p BrowserPage) target(ctx context.Context, sel string) browser.Target {
	t := browser.Target{Selector: sel, Wait: 5 * time.Second}
	if d, ok := ctx.Deadline(); ok {
		t.Wait = min(t.Wait, time.Until(d))
	}
	return t
}

// Act implements Page.
func (p BrowserPage) Act(ctx context.Context, s Step, sel, value string, values []string) error {
	navs := p.B.Navs(p.Tab)
	var err error
	t := p.target(ctx, sel)
	switch s.Action {
	case ActClick:
		err = p.B.Click(ctx, p.Tab, t, browser.ClickOptions{})
	case ActHover:
		err = p.B.Hover(ctx, p.Tab, t)
	case ActPress:
		if sel == "" {
			t = browser.Target{}
		}
		err = p.B.Press(ctx, p.Tab, t, s.Key)
	case ActFill:
		err = p.B.Fill(ctx, p.Tab, t, value)
	case ActType:
		err = p.B.Type(ctx, p.Tab, t, value, s.Submit)
	case ActSelect:
		_, err = p.B.Select(ctx, p.Tab, t, values)
	default:
		return fmt.Errorf("unknown action %q", s.Action)
	}
	if err != nil {
		return err
	}
	p.B.Settle(context.WithoutCancel(ctx), p.Tab, navs, 10*time.Second)
	return nil
}

// Count implements Page.
func (p BrowserPage) Count(ctx context.Context, sel string) (int, error) {
	r, err := p.B.Query(ctx, p.Tab, sel, nil, 1, 1)
	return r.Count, err
}

// Extract implements Page.
func (p BrowserPage) Extract(ctx context.Context, sel, format, scope string) (string, error) {
	text, _, err := p.B.Extract(ctx, p.Tab, browser.Target{Selector: sel, Wait: 5 * time.Second}, format != "text", sel == "" && scope != "full", 20000)
	if err == nil && strings.TrimSpace(text) == "" {
		return "", errors.New("no visible text")
	}
	return text, err
}

// Query implements Page.
func (p BrowserPage) Query(ctx context.Context, sel string, attrs []string, limit int) (any, error) {
	if limit <= 0 {
		limit = 50
	}
	var r browser.QueryResult
	var err error
	// A list may still be rendering: wait for a first match.
	for {
		r, err = p.B.Query(ctx, p.Tab, sel, attrs, limit, 200)
		if err != nil || r.Count > 0 || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
	if err != nil {
		return nil, err
	}
	for i := range r.Items {
		r.Items[i].Selector = "" // positional selectors are not part of the answer
	}
	raw, _ := json.Marshal(r)
	var out any
	_ = json.Unmarshal(raw, &out)
	return out, nil
}

// Wait implements Page.
func (p BrowserPage) Wait(ctx context.Context, sel, text string) error {
	for {
		if sel != "" {
			if r, err := p.B.Query(ctx, p.Tab, sel, nil, 1, 1); err == nil && r.Count > 0 {
				return nil
			}
		} else {
			raw, _ := json.Marshal(text)
			v, err := p.B.Evaluate(ctx, p.Tab, "(document.body ? document.body.innerText : '').includes("+string(raw)+")")
			if err == nil && string(v) == "true" {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			if sel != "" {
				return fmt.Errorf("no element matches %s", sel)
			}
			return fmt.Errorf("the page does not show %q", text)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// fetchJS makes a request from the page with its cookies and returns the
// status and the answer's text.
const fetchJS = `(async (m, u, h, b, max) => {
  const r = await fetch(u, {method: m, headers: h, body: b === "" ? undefined : b, credentials: "include", redirect: "follow"});
  const t = await r.text();
  return t.length > max ? {status: r.status, big: true} : {status: r.status, body: t};
})`

// Fetch implements Page.
func (p BrowserPage) Fetch(ctx context.Context, method, url string, headers map[string]string, body string) (int, []byte, error) {
	args, _ := json.Marshal([]any{method, url, headers, body, maxAnswer})
	expr := fetchJS + "(..." + string(args) + ")"
	raw, err := p.B.Evaluate(ctx, p.Tab, expr)
	if err != nil {
		return 0, nil, fmt.Errorf("the call failed in the page: %w", err)
	}
	var res struct {
		Status int    `json:"status"`
		Body   string `json:"body"`
		Big    bool   `json:"big"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return 0, nil, err
	}
	if res.Big {
		return res.Status, nil, fmt.Errorf("the answer is over %d bytes", maxAnswer)
	}
	return res.Status, []byte(res.Body), nil
}

// PageValues implements Page.
func (p BrowserPage) PageValues(ctx context.Context) ([]browser.PageValue, error) {
	return p.B.PageValues(ctx, p.Tab)
}

// Mark implements Page.
func (p BrowserPage) Mark() int64 { return p.B.CallSeq() }

// Calls implements Page.
func (p BrowserPage) Calls(after int64) []browser.Request {
	r, _ := p.B.Calls(after)
	return r
}

// Sent implements Page.
func (p BrowserPage) Sent(after int64) []browser.Request { return p.B.Sent(after) }

// Describe implements Page.
func (p BrowserPage) Describe(ctx context.Context, sel string) (browser.Element, error) {
	return p.B.Describe(ctx, p.Tab, p.target(ctx, sel))
}

// Body implements Page.
func (p BrowserPage) Body(ctx context.Context, r browser.Request) ([]byte, error) {
	return p.B.ResponseBodyOf(ctx, r, maxAnswer)
}

// Snapshot implements Page.
func (p BrowserPage) Snapshot(ctx context.Context) (string, error) {
	text, _, err := p.B.Snapshot(ctx, p.Tab, browser.SnapshotOptions{Interactive: true, MaxChars: 12000})
	return text, err
}

// URL implements Page.
func (p BrowserPage) URL() string { return p.B.URL(p.Tab) }
