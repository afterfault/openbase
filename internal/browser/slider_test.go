// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"strings"
	"testing"
)

// Fill sets a slider to a number and the page hears about it. An agent had
// to press an arrow key once per step before.
func TestRealFillSlider(t *testing.T) {
	b, site := realBrowser(t, map[string]string{"/": `<title>Slider</title>
<input id=rate type=range min=0 max=10 step=0.5 value=4 aria-label=Rate>
<input id=off type=range disabled aria-label=Off>
<p id=log></p>
<script>
const say = e => document.getElementById("log").textContent += e.type + "=" + e.target.value + " ";
rate.addEventListener("input", say); rate.addEventListener("change", say);
</script>`})
	ctx := t.Context()
	if _, err := b.Navigate(ctx, "", site+"/", 0); err != nil {
		t.Fatal(err)
	}
	heard := func() string {
		t.Helper()
		r, err := b.Query(ctx, "", "#log", nil, 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		return r.Items[0].Text
	}
	rate := Target{Selector: "#rate"}
	if err := b.Fill(ctx, "", rate, "7.5"); err != nil {
		t.Fatal(err)
	}
	if got := heard(); got != "input=7.5 change=7.5" {
		t.Fatalf("the page heard %q", got)
	}
	// The value it already has: nothing to tell the page.
	if err := b.Fill(ctx, "", rate, "7.5"); err != nil {
		t.Fatal(err)
	}
	if got := heard(); got != "input=7.5 change=7.5" {
		t.Fatalf("the page heard %q", got)
	}
	for _, c := range []struct{ value, want string }{
		{"11", "the slider is at 10, not 11: it goes from 0 to 10 in steps of 0.5"},
		{"high", "a slider takes a number"},
		{"", "a slider takes a number"},
	} {
		if err := b.Fill(ctx, "", rate, c.value); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("fill %q: %v, want %q", c.value, err, c.want)
		}
	}
	if err := b.Fill(ctx, "", Target{Selector: "#off"}, "5"); err == nil {
		t.Error("filled a disabled slider")
	}
}
