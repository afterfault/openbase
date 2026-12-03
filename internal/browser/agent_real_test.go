// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"bytes"
	"image/png"
	"slices"
	"testing"
)

// The selectors below are ones agents passed in real runs that querySelector
// refused; each must reach the element it names.
const agentSelectorsHTML = "<p id=out></p>" +
	"<button onclick=\"out.textContent='sort'\">SORT BY</button>" +
	"<button onclick=\"out.textContent='no'\">No</button><button onclick=\"out.textContent='not'\">Notify me</button>" +
	"<a href='#' onclick=\"out.textContent='more';return false\">View More</a>" +
	"<label onclick=\"out.textContent='price'\"><input type=radio name=s> Price: low to high</label>" +
	"<h2 onclick=\"out.textContent='h2'\">Sony WH-CH720N</h2>" +
	"<button onclick=\"out.textContent='sortcolon'\">Sort: Featured</button>" +
	"<div id=cal><div onclick=\"out.textContent='month'\"><span>December 2026</span></div></div>"

func TestRealSelectorsFromAgentRuns(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/s": agentSelectorsHTML})
	open(t, b, base+"/s")
	for sel, want := range map[string]string{
		"text=SORT BY":                           "sort",
		"text=sort by":                           "sort",
		"text=\"No\"":                            "no",
		"text=View More":                         "more",
		"label:has-text(\"Price: low to high\")": "price",
		"h2:has-text(\"WH-CH720N\")":             "h2",
		"button:has-text(\"Sort:\")":             "sortcolon",
		"text=December 2026 >> xpath=..":         "month",
		"#out ~ button:has-text(\"No\")":         "no",
	} {
		if _, err := b.Evaluate(t.Context(), "", "out.textContent=''"); err != nil {
			t.Fatal(err)
		}
		if err := b.Click(t.Context(), "", Target{Selector: sel}, ClickOptions{}); err != nil {
			t.Errorf("%s: %v", sel, err)
			continue
		}
		if got := jsValue(t, b, "out.textContent"); got != want {
			t.Errorf("%s clicked %q, want %q", sel, got, want)
		}
	}
	// Valid CSS is left to the page's own engine.
	if steps, err := compileSelector("label > input[name=s]:checked, #out"); err != nil || steps != nil {
		t.Fatalf("plain CSS compiled to %v, %v", steps, err)
	}
}

// TestRealTypeFollowsRerender: the input is replaced after the snapshot (a
// framework re-render); typing by its ref finds the new one and types once.
func TestRealTypeFollowsRerender(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/f": "<div id=w></div><script>" +
		"function r(){w.innerHTML='<input aria-label=Search>';}r();</script>"})
	open(t, b, base+"/f")
	refs := snapshotRefs(t, b, "textbox", "Search")
	if len(refs) != 1 {
		t.Fatalf("refs %v", refs)
	}
	if _, err := b.Evaluate(t.Context(), "", "r()"); err != nil {
		t.Fatal(err)
	}
	if err := b.Type(t.Context(), "", Target{Ref: refs[0]}, "Bitcoin", false); err != nil {
		t.Fatal(err)
	}
	if v := jsValue(t, b, "document.querySelector('input').value"); v != "Bitcoin" {
		t.Fatalf("value %q", v)
	}
}

const wrappedSelectHTML = "<p id=out></p>" +
	"<label for=st>State</label><div id=wrap class=select-wrap><select id=st onchange='out.textContent=this.value'><option>Ohio</option><option>New York</option></select></div>" +
	"<div id=ng class=ng-select onclick='openNg()'><div class=ng-value>Division</div><input role=combobox aria-expanded=false aria-autocomplete=list></div>" +
	"<button id=plain>Plain</button>" +
	"<script>function openNg(){if(document.getElementById('ngp'))return;const p=document.createElement('div');p.id='ngp';p.setAttribute('role','listbox');" +
	"for(const s of ['Criminal Division','Civil Division']){const o=document.createElement('div');o.setAttribute('role','option');o.textContent=s;" +
	"o.onclick=e=>{e.stopPropagation();out.textContent='picked '+s;p.remove();};p.appendChild(o);}document.body.appendChild(p);}</script>"

// TestRealSelectOptionOnWrappers: select_option on what agents point at
// instead of the <select> or the combobox itself.
func TestRealSelectOptionOnWrappers(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/w": wrappedSelectHTML})
	for _, c := range []struct{ sel, value, want string }{
		{"label[for=st]", "New York", "New York"},
		{"#wrap", "New York", "New York"},
		{"#ng", "Civil Division", "picked Civil Division"},
	} {
		open(t, b, base+"/w")
		picked, err := b.Select(t.Context(), "", Target{Selector: c.sel}, []string{c.value})
		if err != nil {
			t.Errorf("%s: %v", c.sel, err)
			continue
		}
		if got := jsValue(t, b, "out.textContent"); got != c.want || !slices.Contains(picked, c.value) {
			t.Errorf("%s: did %q, picked %v", c.sel, got, picked)
		}
	}
	open(t, b, base+"/w")
	if _, err := b.Select(t.Context(), "", Target{Selector: "#plain"}, []string{"x"}); err == nil {
		t.Fatal("a plain button took select_option")
	}
}

const overlayHTML = "<style>body{margin:0;height:3000px;font:16px sans-serif}" +
	"header{position:sticky;top:0;height:80px;background:#f00}" +
	"#logo{display:inline-block;width:40px;height:40px;background:#ff0}" +
	"#fab{position:fixed;top:160px;left:30px;width:60px;height:60px;background:#00f;border-radius:30px}" +
	"#card{margin-top:320px;width:400px;height:200px;background:#0f0}</style>" +
	"<header><span id=logo></span></header><button id=fab></button><div id=card></div>" +
	"<script>scrollTo(0,360)</script>"

// colours counts the pixels of img that are mostly red, blue, green and yellow.
func colours(t *testing.T, shot []byte) (red, blue, green, yellow int) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(shot))
	if err != nil {
		t.Fatal(err)
	}
	r := img.Bounds()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			cr, cg, cb, _ := img.At(x, y).RGBA()
			hi, lo := func(v uint32) bool { return v>>8 > 200 }, func(v uint32) bool { return v>>8 < 60 }
			switch {
			case hi(cr) && hi(cg) && lo(cb):
				yellow++
			case hi(cr) && lo(cg) && lo(cb):
				red++
			case lo(cr) && lo(cg) && hi(cb):
				blue++
			case lo(cr) && hi(cg) && lo(cb):
				green++
			}
		}
	}
	return
}

// TestRealElementScreenshotHidesOverlays: a sticky header and a floating
// button drawn over the element are left out of its screenshot, and are
// back afterwards; an element inside the header keeps the header.
func TestRealElementScreenshotHidesOverlays(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/o": overlayHTML})
	open(t, b, base+"/o")
	view, err := b.Screenshot(t.Context(), "", ScreenshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if red, blue, _, _ := colours(t, view); red == 0 || blue == 0 {
		t.Fatalf("the page does not show its overlays: red %d blue %d", red, blue)
	}
	if top := jsValue(t, b, "Math.round(card.getBoundingClientRect().top)"); top != "40" {
		t.Fatalf("card top %s, want 40 (under the header)", top)
	}
	shot, err := b.Screenshot(t.Context(), "", ScreenshotOptions{Target: Target{Selector: "#card"}})
	if err != nil {
		t.Fatal(err)
	}
	red, blue, green, _ := colours(t, shot)
	if red != 0 || blue != 0 || green < 400*200*9/10 {
		t.Fatalf("card shot: red %d blue %d green %d (of %d)", red, blue, green, 400*200)
	}
	if v := jsValue(t, b, "[getComputedStyle(document.querySelector('header')).visibility, getComputedStyle(fab).visibility, document.querySelector('header').style.cssText, fab.style.cssText].join('|')"); v != "visible|visible||" {
		t.Fatalf("overlays not restored: %s", v)
	}
	logo, err := b.Screenshot(t.Context(), "", ScreenshotOptions{Target: Target{Selector: "#logo"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, yellow := colours(t, logo); yellow < 40*40*9/10 {
		t.Fatalf("an element inside the sticky header lost it: yellow %d", yellow)
	}
}
