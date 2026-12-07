// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// longPage is 400 products in main and the filters in a sidebar after it.
func longPage() string {
	var sb strings.Builder
	sb.WriteString(`<header><nav aria-label=Main><a href="/">Home</a></nav></header><main><h1>Laptops</h1><p id=count>400 results</p><ul>`)
	for i := range 400 {
		fmt.Fprintf(&sb, `<li><a href="/p/%d">Laptop model %d</a> <span>Price: $%d</span> <button>Add to cart</button></li>`, i, i, 300+i*5)
	}
	sb.WriteString(`</ul></main><aside aria-label=Filters><h2>Price Range</h2><label><input type=checkbox id=cheap>Under $500</label></aside><footer>Shop</footer>
<script>cheap.onchange = async () => { const r = await fetch("/api/count"); count.textContent = await r.text(); };</script>`)
	return sb.String()
}

// TestRealChangesWaitForTheFetch: a filter whose count arrives by a slow
// fetch is reported with the new count; find and the change report give
// refs that work, and the cost of a report is logged.
func TestRealChangesWaitForTheFetch(t *testing.T) {
	// The count comes from another server, 600 ms after it is asked.
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(600 * time.Millisecond)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = fmt.Fprint(w, "12 results")
	}))
	t.Cleanup(api.Close)
	shop := strings.Replace(longPage(), "/api/count", api.URL+"/count", 1)
	late := strings.Replace(shop, "cheap.onchange = async () => {", "cheap.onchange = () => setTimeout(async () => {", 1)
	late = strings.Replace(late, "count.textContent = await r.text(); };", "count.textContent = await r.text(); }, 40);", 1)
	b, base := realBrowser(t, map[string]string{"/shop": shop, "/late": late})
	open(t, b, base+"/shop")
	found, _, err := b.Snapshot(t.Context(), "", SnapshotOptions{Find: "under \\$500", MaxChars: 12000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(found, `in complementary "Filters" [ref=e`) {
		t.Fatalf("find:\n%s", found)
	}
	ref := snapshotRefs(t, b, "checkbox", "Under $500")[0]
	seq := b.Seq()
	if err := b.Click(t.Context(), "", Target{Ref: ref}, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	out, err := b.Changes(t.Context(), "", seq, 1500, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("change report in %v:\n%s", time.Since(start), out)
	if !strings.Contains(out, `text: "12 results"`) || !strings.Contains(out, `(was "400 results")`) {
		t.Fatalf("the fetched count is not in the report:\n%s", out)
	}
	// A fetch the page starts a moment after the click is waited for too.
	open(t, b, base+"/late")
	ref = snapshotRefs(t, b, "checkbox", "Under $500")[0]
	seq = b.Seq()
	if err := b.Click(t.Context(), "", Target{Ref: ref}, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	if out, err = b.Changes(t.Context(), "", seq, 1500, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `text: "12 results"`) {
		t.Fatalf("a fetch started 40 ms after the click is not in the report:\n%s", out)
	}
	open(t, b, base+"/shop")
	for range 3 {
		start = time.Now()
		tree, err := b.axTree(t.Context(), b.tabs[0], "")
		if err != nil {
			t.Fatal(err)
		}
		fetched := time.Since(start)
		see(tree)
		treeRefs(tree)
		t.Logf("%d nodes: tree read in %v, compared in %v", len(tree.order), fetched, time.Since(start)-fetched)
	}
}

// TestRealSettleWaitsForATimerHandler: a checkbox whose handler updates
// the page from a 100 ms timer is reported with the update (ticking the box
// is not a DOM mutation, so Settle waits for a first change after a click),
// and a new small page comes back whole in the format asked for.
func TestRealSettleWaitsForATimerHandler(t *testing.T) {
	filter := `<main><h1>Results</h1><label><input type=checkbox id=stock onchange=apply()> In stock only</label><p id=count>400 results</p></main>
<script>function apply() { setTimeout(() => { count.textContent = (stock.checked ? 37 : 400) + " results"; }, 100); }</script>`
	small := `<header><h1>Shop</h1></header><main><button>Color</button></main>`
	b, base := realBrowser(t, map[string]string{"/filter": filter, "/small": small})
	open(t, b, base+"/filter")
	ref := snapshotRefs(t, b, "checkbox", "In stock only")[0]
	b.Baseline(t.Context(), "")
	seq, navs := b.Seq(), b.Navs("")
	if err := b.Click(t.Context(), "", Target{Ref: ref}, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	b.Settle(t.Context(), "", navs, 10*time.Second)
	out, err := b.Changes(t.Context(), "", seq, 1500, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("settle and report in %v:\n%s", time.Since(start), out)
	if !strings.Contains(out, `text: "37 results"`) {
		t.Fatalf("the timer's update is not in the report:\n%s", out)
	}
	for _, c := range []struct {
		compact bool
		want    string
	}{{false, "banner [ref=e"}, {true, "== banner =="}} {
		seq, navs = b.Seq(), b.Navs("")
		if _, err := b.Evaluate(t.Context(), "", fmt.Sprintf("location.href = %q", base+"/small")); err != nil {
			t.Fatal(err)
		}
		b.Settle(t.Context(), "", navs, 10*time.Second)
		out, err := b.Changes(t.Context(), "", seq, 1500, c.compact)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "new page") || !strings.Contains(out, c.want) {
			t.Fatalf("new page (compact %v) has no %q:\n%s", c.compact, c.want, out)
		}
	}
}
