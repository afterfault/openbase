// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"strings"
	"testing"
)

const queryHTML = `<!doctype html><title>Results</title>
<ul>
<li><a class=result href="/item/1" onclick="document.title='one';return false">First   result</a></li>
<li><a class=result href="/item/2" onclick="document.title='two';return false">Second result</a></li>
<li><a class=result href="/item/3" onclick="document.title='three';return false">Third result</a></li>
<li style="display:none"><a class=result href="/item/4">Hidden result</a></li>
</ul>
<form><input name=q value="laptops"><input type=password name=pw value="hunter2"><button>Go</button></form>`

// TestRealQuery: query reads matches as data without running the caller's
// script, gives selectors that act on one match, and never reads a password.
func TestRealQuery(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/results": queryHTML})
	open(t, b, base+"/results")
	ctx := t.Context()
	r, err := b.Query(ctx, "", "a.result", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if r.Count != 4 || len(r.Items) != 4 {
		t.Fatalf("count %d, items %d", r.Count, len(r.Items))
	}
	first := r.Items[0]
	if first.Text != "First result" || first.Attrs["href"] != base+"/item/1" || first.Tag != "a" || first.Hidden {
		t.Fatalf("first item: %+v", first)
	}
	if !r.Items[3].Hidden {
		t.Fatalf("the hidden link is not marked hidden: %+v", r.Items[3])
	}
	if r.Items[1].Selector != "a.result >> nth=1" {
		t.Fatalf("selector %q", r.Items[1].Selector)
	}
	if err := b.Click(ctx, "", Target{Selector: r.Items[1].Selector}, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := b.eval(ctx, b.tabs[0], "document.title", &title); err != nil || title != "two" {
		t.Fatalf("the item's selector clicked %q, want two", title)
	}

	r, err = b.Query(ctx, "", "input", []string{"name", "value"}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if r.Items[0].Attrs["value"] != "laptops" {
		t.Fatalf("text input: %+v", r.Items[0])
	}
	if v, ok := r.Items[1].Attrs["value"]; ok || r.Items[1].Attrs["name"] != "pw" {
		t.Fatalf("password field read as %q: %+v", v, r.Items[1])
	}

	r, err = b.Query(ctx, "", "a.result", nil, 2, 0)
	if err != nil || r.Count != 4 || len(r.Items) != 2 {
		t.Fatalf("limit 2: %+v %v", r, err)
	}
	r, err = b.Query(ctx, "", "a.result, button", nil, 0, 0)
	if err != nil || r.Count != 5 || r.Items[0].Selector != "" {
		t.Fatalf("selector list: %+v %v", r, err)
	}
	if _, err := b.Query(ctx, "", "a[[", nil, 0, 0); err == nil || !strings.Contains(err.Error(), "selector") {
		t.Fatalf("invalid selector: %v", err)
	}
}
