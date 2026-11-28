// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package fetch

import (
	"strings"
	"testing"
)

func TestMarkdown(t *testing.T) {
	page := `<!doctype html><html><head><title>T</title><style>p{color:red}</style><script>var x = "<p>no</p>";</script></head>
<body><h1>Hello &amp; welcome</h1><p>Some <strong>bold</strong> and <em>soft</em> text with a <a href="/docs?a=1">link</a>.</p>
<ul><li>one</li><li>two <code>x_y</code></li></ul><ol><li>first</li><li>second</li></ol>
<pre>line 1
  line 2</pre><img src="logo.png" alt="Logo"><!-- hidden --><p>a<br>b</p></body></html>`
	md := Markdown(page, "https://example.com/start/")
	for _, want := range []string{"# Hello & welcome", "Some **bold** and *soft* text with a [link](https://example.com/docs?a=1).",
		"- one\n- two `x\\_y`", "1. first\n2. second", "```\nline 1\n  line 2\n```", "![Logo](https://example.com/start/logo.png)", "a\\\nb"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
	for _, bad := range []string{"color:red", "no</p>", "hidden", "<"} {
		if strings.Contains(md, bad) {
			t.Errorf("markdown contains %q:\n%s", bad, md)
		}
	}
	text := Text(page)
	if !strings.Contains(text, "Hello & welcome") || !strings.Contains(text, "Some bold and soft text with a link.") || strings.Contains(text, "**") {
		t.Errorf("unexpected text:\n%s", text)
	}
}
