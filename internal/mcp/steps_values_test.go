// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"strings"
	"testing"
)

// A step keeps neither what was typed into an ordinary field nor the values
// a page's fields show (review of PR #51: an address typed into a
// non-secret field was kept in the step's input and its output).
func TestStepsKeepNoFieldValues(t *testing.T) {
	const address = "Jane Roe, 1 Main Street"
	in := string(redact([]byte(`{"ref":"e12","text":"`+address+`"}`), nil))
	if strings.Contains(in, "Main Street") || !strings.Contains(in, `"[23 chars]"`) {
		t.Errorf("step input: %s", in)
	}
	for _, args := range []string{
		`{"selector":"#address","value":"` + address + `"}`,
		`{"fields":[{"ref":"e3","value":"` + address + `"},{"name":"city","values":["Springfield","` + address + `"]}]}`,
	} {
		if got := string(redact([]byte(args), nil)); strings.Contains(got, "Main Street") || strings.Contains(got, "Springfield") {
			t.Errorf("redact(%s) = %s", args, got)
		}
	}
	// Other arguments stay readable.
	if got := string(redact([]byte(`{"url":"https://shop.test/checkout","ref":"e12"}`), nil)); !strings.Contains(got, "shop.test/checkout") || !strings.Contains(got, "e12") {
		t.Errorf("redact dropped ordinary arguments: %s", got)
	}

	for _, page := range []string{
		"- textbox \"Shipping address\" [ref=e12] value=\"" + address + "\"\n- heading \"Welcome\"",
		"- textbox \"Shipping address\" [ref=e12]: \"" + address + "\"\n- heading \"Welcome\"",
		"== form ==\n[e12] textbox Shipping address (focused) = \"" + address + "\"\n[e13] button Pay",
		"<input name=a value='" + address + "'>",
		"  - textbox \"Note\" [ref=e14]: \"say \\\"" + address + "\\\"\"",
		// Chromium shows a field's value again as its child text.
		"- combobox \"Ship to\" [ref=e7]: \"" + address + "\"\n  - MenuListPopup [ref=e8]\n    - option \"Home\" [ref=e9]\n    - option \"" + address + "\" [selected] [ref=e10]",
		"- main [ref=e10]\n  - LabelText [ref=e11]\n    - text: \"Address\"\n    - textbox \"Address\" [ref=e3]: \"" + address + "\"\n      - text: \"" + address + "\"\n  - heading \"Welcome\" [ref=e4]",
	} {
		out := clip(scrub(page, nil), 2000)
		if strings.Contains(out, "Main Street") {
			t.Errorf("page text kept in the step output: %s", out)
		}
		if !strings.Contains(out, " chars]") {
			t.Errorf("the value's length was not kept: %s", out)
		}
	}
	if got := scrub("  - LabelText [ref=e11]\n    - text: \"Address\"\n    - textbox \"Address\" [ref=e3]: \"x\"\n      - text: \"x\"\n  - text: \"Welcome\"", nil); got != "  - LabelText [ref=e11]\n    - text: \"Address\"\n    - textbox \"Address\" [ref=e3]: [1 chars]\n      - text: [1 chars]\n  - text: \"Welcome\"" {
		t.Errorf("a field's child text: %q", got)
	}
	// Text that only mentions a value is kept.
	if got := scrub("- heading \"Set value = 3\" [ref=e2]\n- paragraph: Prices", nil); got != "- heading \"Set value = 3\" [ref=e2]\n- paragraph: Prices" {
		t.Errorf("scrub changed ordinary text: %q", got)
	}
}

// The change report after an action shows an edited field's new value and,
// in "(was ...)", its old one. A step keeps neither (review of PR #134: the
// stored output of type kept the typed text). A renamed element's old name
// stays readable.
func TestStepsKeepNoChangedFieldValues(t *testing.T) {
	const typed, old = "zebrafish", "Jane Roe, 1 Main Street"
	for _, report := range []string{
		"~ searchbox \"Search products\" [ref=e5]: \"" + typed + "\" (was \"\")",
		"main:\n  ~ textbox \"Address\" [ref=e6]: \"" + typed + "\" (was \"" + old + "\")",
		"  ~ textbox \"Address\" [ref=e6]: \"" + typed + "\" (was \"Street\" \"" + old + "\")",
		"~ combobox \"Country\" [ref=e7] (was \"" + old + "\")",
		"in main [ref=e9]:\n  + text \"3 results for \\\"" + typed + "\\\"\"\n  + link \"Next\" [ref=e10]",
		"text gone: \"Searching for " + typed + "\"\nin main [ref=e9]:",
	} {
		out := scrub(report, nil)
		if strings.Contains(out, typed) || strings.Contains(out, "Main Street") {
			t.Errorf("a field value was kept in the step output: %s", out)
		}
		if !strings.Contains(out, " chars]") || !strings.Contains(out, "[ref=e") {
			t.Errorf("the report lost its shape: %s", out)
		}
	}
	// The compact view (core and browse profiles): a <select>'s line goes on
	// with its options after the value (PR #190), a new page shown whole
	// after a click, and a landmark cut to a line.
	for _, view := range []string{
		"[e516] combobox Country = \"" + typed + "\" options: Canada | India | United States",
		"new page, 9 elements:\n== form ==\n[e3] textbox Email = \"" + typed + "\"\n[e4] searchbox Search (focused) = \"" + typed + "\"\n[e5] combobox Size = \"" + typed + "\" options: Small | Large",
		"== navigation Main == same as before (9 elements, their earlier refs still work; snapshot ref=e544 lists it)\n== main ==\n[e7] textbox Address = \"" + typed + "\"",
		// select_option's result names the options it picked.
		"selected [\"" + typed + "\"]\nchanges:\nin main [ref=e23]:\n  ~ combobox \"Size\" [ref=e3]: \"" + typed + "\" (was \"Small\")",
	} {
		out := scrub(view, nil)
		if strings.Contains(out, typed) {
			t.Errorf("a field value was kept in the step output: %s", out)
		}
		if !strings.Contains(out, " chars]") {
			t.Errorf("the value's length was not kept: %s", out)
		}
	}
	if got := scrub("[e516] combobox Country = \""+typed+"\" options: Canada | India", nil); got != "[e516] combobox Country = [9 chars] options: Canada | India" {
		t.Errorf("the select line lost its options: %q", got)
	}
	const renamed = "~ button \"Save\" [ref=e8] (was \"Edit\")"
	if got := scrub(renamed, nil); got != renamed {
		t.Errorf("scrub changed a renamed button: %q", got)
	}
}
