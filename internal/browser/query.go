// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

// QueryItem is one element a query matched.
type QueryItem struct {
	// Selector targets this element in a later call: the query's selector
	// with ">> nth=" and its index. Empty for a selector list (a, b), where
	// an index would not name one element.
	Selector string            `json:"selector,omitempty"`
	Tag      string            `json:"tag"`
	Text     string            `json:"text,omitempty"`
	Attrs    map[string]string `json:"attrs,omitempty"`
	// Hidden is true for an element that takes no space on the page.
	Hidden bool `json:"hidden,omitempty"`
}

// QueryResult is what a query found: how many elements match, and the
// first of them.
type QueryResult struct {
	Count int         `json:"count"`
	Items []QueryItem `json:"items"`
}

// Query limits.
const (
	DefaultQueryLimit = 50
	MaxQueryLimit     = 500
	DefaultQueryText  = 200
	maxQueryText      = 2000
	maxQueryAttr      = 500
)

// queryJS reads the elements a selector matched. It runs only this fixed
// function, with the caller's values passed as JSON: no script of the
// caller's runs in the page. A password field's value is never read.
const queryJS = `(els, attrs, limit, maxText) => {
  const norm = s => (s || "").replace(/\s+/g, " ").trim();
  const items = [];
  for (let i = 0; i < els.length && items.length < limit; i++) {
    const e = els[i];
    const it = { i, tag: e.tagName.toLowerCase() };
    const text = norm(e.innerText !== undefined ? e.innerText : e.textContent);
    if (text) it.text = text.slice(0, maxText);
    const a = {};
    for (const n of attrs) {
      let v = null;
      if (n === "value") {
        if (e.type === "password") continue;
        if ("value" in e) v = String(e.value);
      } else if ((n === "href" || n === "src" || n === "action") && typeof e[n] === "string" && e[n]) {
        v = e[n];
      } else {
        v = e.getAttribute(n);
      }
      if (v !== null && v !== "") a[n] = v.slice(0, 500);
    }
    if (Object.keys(a).length) it.attrs = a;
    const r = e.getBoundingClientRect();
    if (!(r.width > 0 && r.height > 0)) it.hidden = true;
    items.push(it);
  }
  return { count: els.length, items };
}`

// Query reads the elements a selector (CSS or the Playwright-style forms)
// matches: their count and, for the first limit of them, their tag, visible
// text cut at maxText characters, the named attributes (href, src and
// action as absolute URLs), and a selector for each. It reads the page only.
func (b *Browser) Query(ctx context.Context, tabID, sel string, attrs []string, limit, maxText int) (QueryResult, error) {
	switch {
	case limit <= 0:
		limit = DefaultQueryLimit
	case limit > MaxQueryLimit:
		limit = MaxQueryLimit
	}
	switch {
	case maxText <= 0:
		maxText = DefaultQueryText
	case maxText > maxQueryText:
		maxText = maxQueryText
	}
	if attrs == nil {
		attrs = []string{"href"}
	}
	all, err := allExpr(sel)
	if err != nil {
		return QueryResult{}, fmt.Errorf("%w; %s", err, selectorHelp)
	}
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return QueryResult{}, err
	}
	defer b.release(tab)
	args, _ := json.Marshal(attrs)
	expr := "(" + queryJS + ")(" + all + ", " + string(args) + ", " + strconv.Itoa(limit) + ", " + strconv.Itoa(maxText) + ")"
	var raw struct {
		Count int `json:"count"`
		Items []struct {
			I int `json:"i"`
			QueryItem
		} `json:"items"`
	}
	if err := b.eval(ctx, tab, expr, &raw); err != nil {
		return QueryResult{}, fmt.Errorf("invalid selector %s: %w; %s", jsString(sel), err, selectorHelp)
	}
	list, _ := splitTop(sel, ",")
	out := QueryResult{Count: raw.Count, Items: make([]QueryItem, len(raw.Items))}
	for k, it := range raw.Items {
		if len(list) == 1 {
			it.Selector = sel + " >> nth=" + strconv.Itoa(it.I)
		}
		out.Items[k] = it.QueryItem
	}
	return out, nil
}
