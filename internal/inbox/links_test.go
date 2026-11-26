// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package inbox

import (
	"slices"
	"testing"
)

func TestExtractLinks(t *testing.T) {
	html := `<link href="https://cdn.test/style.css">
<a class="btn" HREF="https://app.test/v?a=1&amp;b=2">go</a>
<a href='https://app.test/single'>s</a>
<a href=https://app.test/bare>b</a>
<a href="mailto:help@app.test">m</a><a href="javascript:alert(1)">j</a>
<a href="https://app.test/v?a=1&amp;b=2">dup</a>
<a href="https://app.test/wrapped
?x=1">w</a>`
	text := "Visit https://app.test/v?a=1&b=2. Or (https://app.test/paren). " +
		"Docs: https://en.wikipedia.org/wiki/Foo_(bar), and http://plain.test/x!"
	got := extractLinks(html, text)
	want := []string{
		"https://app.test/v?a=1&b=2",
		"https://app.test/single",
		"https://app.test/bare",
		"https://app.test/wrapped?x=1",
		"https://app.test/paren",
		"https://en.wikipedia.org/wiki/Foo_(bar)",
		"http://plain.test/x",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("links\n got %q\nwant %q", got, want)
	}
	if got := extractLinks("", ""); got == nil || len(got) != 0 {
		t.Fatalf("empty input gave %#v, want empty non-nil", got)
	}
}
