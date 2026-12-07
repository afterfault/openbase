// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"strings"
	"testing"
)

// TestRealSelectIsOneLine: in the compact view a <select> is one line with
// its options, also inside its <label>, where Chromium puts an ignored node
// between the select's popup and its options.
func TestRealSelectIsOneLine(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/p": `<title>Sizes</title><main>
<label>Size <select><option>Small</option><option selected>Big</option></select></label>
<select aria-label="Plain"><option>A</option><option>B</option></select>
<select aria-label="Grouped"><optgroup label="G"><option>X</option></optgroup></select></main>`})
	open(t, b, base+"/p")
	got, _, err := b.Snapshot(t.Context(), "", SnapshotOptions{Compact: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`combobox Size = "Big" options: Small | Big`, `combobox Plain = "A" options: A | B`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "option Small") || strings.Contains(got, "option A") {
		t.Errorf("a select's options kept their own lines:\n%s", got)
	}
	// An option group keeps the lines with refs.
	if !strings.Contains(got, "option X") {
		t.Errorf("the grouped select lost its options:\n%s", got)
	}
}
