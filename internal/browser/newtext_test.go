// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"strings"
	"testing"
)

// A change report shows the text an action brought, next to the elements it
// belongs to, and leaves out what an element's own line already says.
func TestRealReportShowsNewText(t *testing.T) {
	b, site := realBrowser(t, map[string]string{"/": `<title>Shop</title><main>
<h1>Boots</h1><p>Winter sale</p>
<button id=load>Load</button><button id=same>Same</button><button id=clear>Clear</button>
<input aria-label=Note value="old note">
<div id=out></div></main>
<script>
load.onclick = () => { out.innerHTML = '<h2>Two pairs left</h2><ul><li><a href="/a">Lace boot</a><p><span>$</span><span>18</span> with code</p><li><a href="/b">Slip-on</a><p>$17.60</p></ul>'; };
same.onclick = () => { const p = document.querySelector("p"); p.replaceWith(p.cloneNode(true)); };
clear.onclick = () => { document.querySelector("p").remove(); };
</script>`})
	ctx := t.Context()
	if _, err := b.Navigate(ctx, "", site+"/", 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Snapshot(ctx, "", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	click := func(sel string) string {
		t.Helper()
		seq := b.Seq()
		if err := b.Click(ctx, "", Target{Selector: sel}, ClickOptions{}); err != nil {
			t.Fatal(err)
		}
		out, err := b.Changes(ctx, "", seq, 3000, true)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := click("#load")
	last := -1
	for _, want := range []string{"+ heading \"Two pairs left\"", "+ link \"Lace boot\"", "+ text \"$ 18 with code\"", "+ link \"Slip-on\"", "+ text \"$17.60\""} {
		at := strings.Index(got, want)
		if at <= last {
			t.Fatalf("%s is missing or out of order in:\n%s", want, got)
		}
		last = at
	}
	for _, old := range []string{"Winter sale", "Boots\"", "old note", "text \"Lace boot"} {
		if strings.Contains(got, old) {
			t.Errorf("the report repeats %s:\n%s", old, got)
		}
	}
	// The same text in a new node is no change.
	if got := click("#same"); got != "no change on the page" {
		t.Errorf("text drawn again: %s", got)
	}
	if got := click("#clear"); got != "changes:\ntext gone: \"Winter sale\"" {
		t.Errorf("text removed: %s", got)
	}
}
