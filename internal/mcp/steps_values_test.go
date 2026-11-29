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
	} {
		out := clip(scrub(page, nil), 2000)
		if strings.Contains(out, "Main Street") {
			t.Errorf("page text kept in the step output: %s", out)
		}
		if !strings.Contains(out, " chars]") {
			t.Errorf("the value's length was not kept: %s", out)
		}
	}
	// Text that only mentions a value is kept.
	if got := scrub("- heading \"Set value = 3\" [ref=e2]\n- paragraph: Prices", nil); got != "- heading \"Set value = 3\" [ref=e2]\n- paragraph: Prices" {
		t.Errorf("scrub changed ordinary text: %q", got)
	}
}
