// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// A dropdown whose options appear on click, and a status line.
const dropdownPage = `<header><h1>Shop</h1></header><main>
<button id=color aria-expanded=false aria-haspopup=listbox onclick="toggle()">Color</button>
<ul id=menu role=listbox aria-label=Colors hidden><li role=option onclick=pick(this)>Red</li><li role=option onclick=pick(this)>Green</li><li role=option onclick=pick(this)>Blue</li></ul>
<p id=out role=status>nothing picked</p></main>
<script>
function toggle() { menu.hidden = !menu.hidden; color.setAttribute("aria-expanded", String(!menu.hidden)); }
function pick(li) { out.textContent = "picked " + li.textContent; toggle(); }
</script>`

// A filter that changes a result count a moment after it is ticked.
const filterPage = `<main><h1>Results</h1><label><input type=checkbox id=stock onchange=apply()> In stock only</label>
<p id=count>400 results</p><ul id=list></ul></main>
<script>
const all = [...Array(400)].map((_, i) => ({ name: "Item " + i, stock: i % 11 == 0 }));
function render(items) { count.textContent = items.length + " results"; list.innerHTML = items.slice(0, 20).map((x) => "<li><a href='#" + x.name + "'>" + x.name + "</a></li>").join(""); }
function apply() { setTimeout(() => render(stock.checked ? all.filter((x) => x.stock) : all), 100); }
render(all);
</script>`

// resultsPage is a long results page: 400 products in main, then the
// filters in a sidebar after it, as many shops order them. A script builds
// the products, which keeps the page's data: URL short.
const resultsPage = `<header><nav aria-label=Main><a href="#home">Home</a> <a href="#deals">Deals</a></nav></header>
<main><h1>Laptops</h1><p>400 results</p><ul id=list></ul></main>
<aside aria-label=Filters><h2>Brand</h2><label><input type=checkbox>Acme</label><label><input type=checkbox>Globex</label>
<h2>Price Range</h2><label><input type=checkbox>Under $500</label><label><input type=checkbox>$500 to $1000</label><label><input type=checkbox>Over $1000</label></aside>
<footer>Shop footer</footer>
<script>
list.innerHTML = [...Array(400)].map((_, i) => "<li><a href='#p" + i + "'>Laptop model " + i + "</a> <span>Price: $" + (300 + i * 5) + "</span> <button>Add to cart</button></li>").join("");
</script>`

// Actions report what changed on the page, with refs the next call can use,
// and long pages are outlined and searchable instead of cut at the head.
func TestMCPObserveChanges(t *testing.T) {
	f := newStack(t)
	a := connectHTTP(t, f, f.key)
	created, _ := a.call("session_create", nil)
	sid := sessionPattern.FindStringSubmatch(created)[1]
	defer f.release(t, f.key, sid)

	t.Run("navigation outlines the new page", func(t *testing.T) {
		out, _ := a.call("navigate", map[string]any{"url": dataPage("Dropdown", dropdownPage)})
		t.Logf("navigate result, %d chars:\n%s", len(out), out)
		for _, want := range []string{"new page", "banner [ref=e", "main [ref=e"} {
			if !strings.Contains(out, want) {
				t.Fatalf("navigate result has no %q:\n%s", want, out)
			}
		}
	})
	t.Run("opening a dropdown", func(t *testing.T) {
		snap, _ := a.call("snapshot", nil)
		out, _ := a.call("click", map[string]any{"ref": refOf(t, snap, "button", "Color")})
		t.Logf("click result, %d chars (the snapshot it saves is %d chars):\n%s", len(out), len(snap), out)
		for _, want := range []string{`~ button "Color" [expanded]`, `+ option "Red" [ref=e`, `+ option "Blue" [ref=e`, "in main [ref=e"} {
			if !strings.Contains(out, want) {
				t.Fatalf("click result has no %q:\n%s", want, out)
			}
		}
		// A ref from the change report works in the next call.
		picked, _ := a.call("click", map[string]any{"ref": refOf(t, out, "option", "Green")})
		t.Logf("second click result:\n%s", picked)
		for _, want := range []string{`status [ref=e`, `"picked Green" (was "nothing picked")`, `- option "Green"`} {
			if !strings.Contains(picked, want) {
				t.Fatalf("click on the reported option has no %q:\n%s", want, picked)
			}
		}
		if quiet, _ := a.call("click", map[string]any{"ref": refOf(t, snap, "button", "Color"), "observe": "none"}); strings.Contains(quiet, "changes:") || strings.Contains(quiet, "option") {
			t.Fatalf("observe none reported changes:\n%s", quiet)
		}
		t.Logf("click on the dropdown page: %s", clickCost(a, refOf(t, snap, "button", "Color")))
	})
	t.Run("a filter changes the result count", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": dataPage("Filter", filterPage)})
		snap, _ := a.call("snapshot", nil)
		out, _ := a.call("click", map[string]any{"ref": refOf(t, snap, "checkbox", "In stock only")})
		t.Logf("click result, %d chars (the snapshot it saves is %d chars):\n%s", len(out), len(snap), out)
		for _, want := range []string{`text: "37 results"`, `(was "400 results")`, `~ checkbox "In stock only" [checked]`} {
			if !strings.Contains(out, want) {
				t.Fatalf("filter result has no %q:\n%s", want, out)
			}
		}
		if len(out) > 1800 {
			t.Fatalf("change report is %d chars, over its cap:\n%s", len(out), out)
		}
	})
	t.Run("an over-budget snapshot outlines every landmark", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": dataPage("Laptops", resultsPage)})
		short, _ := a.call("snapshot", map[string]any{"maxChars": 3000})
		t.Logf("snapshot over budget, %d chars:\n%s", len(short), short)
		for _, want := range []string{`navigation "Main" [ref=e`, "main [ref=e", `complementary "Filters" [ref=e`, "contentinfo [ref=e", "(not shown)", "find=<text>"} {
			if !strings.Contains(short, want) {
				t.Fatalf("over-budget snapshot has no %q:\n%s", want, short)
			}
		}
		if len(short) > 3200 {
			t.Fatalf("over-budget snapshot is %d chars", len(short))
		}
	})
	t.Run("find on a long results page returns the sidebar", func(t *testing.T) {
		found, _ := a.call("snapshot", map[string]any{"find": "Price Range"})
		t.Logf("find result, %d chars:\n%s", len(found), found)
		if !strings.Contains(found, `in complementary "Filters" [ref=e`) || !strings.Contains(found, `heading "Price Range"`) {
			t.Fatalf("find did not return the sidebar region:\n%s", found)
		}
		// find "price" matches every product too; the sidebar still shows.
		many, _ := a.call("snapshot", map[string]any{"find": "price"})
		if !strings.Contains(many, `checkbox "Under $500"`) || !strings.Contains(many, "more matches not shown") || len(many) > 12500 {
			t.Fatalf("find over budget lost the sidebar or its count (%d chars):\n%s", len(many), many)
		}
		out, _ := a.call("click", map[string]any{"ref": refOf(t, found, "checkbox", "Under $500")})
		if !strings.Contains(out, `~ checkbox "Under $500" [checked]`) {
			t.Fatalf("the ref find returned did not tick the box:\n%s", out)
		}
		brand, _ := a.call("snapshot", map[string]any{"find": "Acme"})
		t.Logf("click on the 400-product page: %s", clickCost(a, refOf(t, brand, "checkbox", "Acme")))
	})
}

// clickCost times clicks on ref with and without the change report.
func clickCost(a agent, ref string) string {
	var with, without []time.Duration
	for range 6 {
		_, _, d := timedResult(a, "click", map[string]any{"ref": ref, "observe": "none"})
		without = append(without, d)
		_, _, d = timedResult(a, "click", map[string]any{"ref": ref})
		with = append(with, d)
	}
	slices.Sort(with)
	slices.Sort(without)
	return fmt.Sprintf("median of 6: %v with the change report, %v without", with[3], without[3])
}
