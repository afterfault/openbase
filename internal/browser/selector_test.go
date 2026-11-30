// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCompileSelector(t *testing.T) {
	cases := []struct{ sel, want string }{
		{"button.primary", "null"},
		{"#email", "null"},
		{"form input[name=q]", "null"},
		{"a[href=\"x>>y\"]", "null"},
		{"input:visibleish", "null"},
		{"button:has-text(\"Price\")", `[{"op":"css","s":"button"},{"op":"hasText","s":"Price"}]`},
		{":has-text('Sign in')", `[{"op":"css","s":"*"},{"op":"hasText","s":"Sign in"}]`},
		{"div > :text(\"Go\")", `[{"op":"css","s":"div \u003e *"},{"op":"text","s":"Go"}]`},
		{":text-is(\"Go\")", `[{"op":"css","s":"*"},{"op":"text","s":"Go","exact":true}]`},
		{"text=\"Sign in\"", `[{"op":"textEngine","s":"Sign in","exact":true}]`},
		{"text=sign in", `[{"op":"textEngine","s":"sign in"}]`},
		{"text=/log\\s*in/i", `[{"op":"textEngineRe","s":"log\\s*in","flags":"i"}]`},
		{"\"Buy now\"", `[{"op":"textEngine","s":"Buy now","exact":true}]`},
		{"role=button[name=\"Save\"]", `[{"op":"role","role":"button","name":"Save"}]`},
		{"role=checkbox[name=\"Terms\" s][checked]", `[{"op":"role","exact":true,"role":"checkbox","name":"Terms","states":{"checked":"true"}}]`},
		{"a:visible", `[{"op":"css","s":"a"},{"op":"visible","exact":true}]`},
		{"li:visible.active > span", `[{"op":"css","s":"li"},{"op":"visible","exact":true},{"op":"match","s":".active"},{"op":"rel","s":" \u003e span"}]`},
		{".card >> text=Buy", `[{"op":"css","s":".card"},{"op":"textEngine","s":"Buy"}]`},
		{"li >> nth=2", `[{"op":"css","s":"li"},{"op":"nth","n":2}]`},
		{"li >> nth=-1", `[{"op":"css","s":"li"},{"op":"nth","n":-1}]`},
		{".list >> li.item", `[{"op":"css","s":".list"},{"op":"within","s":"li.item"}]`},
		{"xpath=//h1", `[{"op":"xpath","s":"//h1"}]`},
		{"//div[@id='x']", `[{"op":"xpath","s":"//div[@id='x']"}]`},
		{"data-testid=save", `[{"op":"css","s":"[data-testid=\"save\"]"}]`},
		{"css=button >> visible=true", `[{"op":"css","s":"button"},{"op":"visible","exact":true}]`},
	}
	for _, c := range cases {
		steps, err := compileSelector(c.sel)
		if err != nil {
			t.Errorf("%s: %v", c.sel, err)
			continue
		}
		got, _ := json.Marshal(steps)
		if string(got) != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.sel, got, c.want)
		}
	}
}

func TestCompileSelectorRejects(t *testing.T) {
	for _, bad := range []string{"", "button >> ", "nth=0", "li >> nth=x", "role=[name=x]", "role=button[foo=1]",
		"frobnicate=x", "text=\"unclosed", "button:has-text(\"x\"", "visible=maybe"} {
		_, err := compileSelector(bad)
		if err == nil {
			t.Errorf("%q accepted", bad)
			continue
		}
		if !strings.Contains(err.Error(), "role=button[name=") {
			t.Errorf("%q: error lacks an example of what works: %v", bad, err)
		}
	}
}

func TestFindExpr(t *testing.T) {
	plain, err := findExpr("#a", false)
	if err != nil || !strings.Contains(plain, `[{"op":"css","s":"#a"}]`) || !strings.HasSuffix(plain, ", false, false)") {
		t.Fatalf("plain CSS: %s %v", plain, err)
	}
	ext, err := findExpr("text=Go", true)
	if err != nil || !strings.Contains(ext, `"op":"textEngine"`) || !strings.HasSuffix(ext, ", false, true)") {
		t.Fatalf("extended: %s %v", ext, err)
	}
	all, err := allExpr("li")
	if err != nil || !strings.HasSuffix(all, ", true, false)") {
		t.Fatalf("all: %s %v", all, err)
	}
}
