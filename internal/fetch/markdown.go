// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package fetch

import (
	"html"
	"net/url"
	"regexp"
	"strings"
)

// A small HTML reader: enough to turn pages into Markdown or text without a
// parser dependency. It is lenient by design; unknown tags pass their text.

type token struct {
	tag     string // lower-case name; "" for text
	closing bool
	attrs   map[string]string
	text    string
}

var attrRE = regexp.MustCompile(`([a-zA-Z_:][-a-zA-Z0-9_:.]*)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>\x60]+)))?`)

func tokenize(src string) []token {
	var out []token
	for len(src) > 0 {
		i := strings.IndexByte(src, '<')
		if i < 0 {
			out = append(out, token{text: src})
			break
		}
		if i > 0 {
			out = append(out, token{text: src[:i]})
			src = src[i:]
		}
		switch {
		case strings.HasPrefix(src, "<!--"):
			end := strings.Index(src, "-->")
			if end < 0 {
				return out
			}
			src = src[end+3:]
			continue
		case strings.HasPrefix(src, "<!") || strings.HasPrefix(src, "<?"):
			end := strings.IndexByte(src, '>')
			if end < 0 {
				return out
			}
			src = src[end+1:]
			continue
		}
		end := strings.IndexByte(src, '>')
		if end < 0 {
			out = append(out, token{text: src})
			break
		}
		raw := src[1:end]
		src = src[end+1:]
		t := token{}
		if strings.HasPrefix(raw, "/") {
			t.closing = true
			raw = raw[1:]
		}
		raw = strings.TrimSuffix(strings.TrimSpace(raw), "/")
		name := raw
		if k := strings.IndexAny(raw, " \t\n\r"); k >= 0 {
			name = raw[:k]
			t.attrs = map[string]string{}
			for _, m := range attrRE.FindAllStringSubmatch(raw[k:], -1) {
				t.attrs[strings.ToLower(m[1])] = html.UnescapeString(m[2] + m[3] + m[4])
			}
		}
		t.tag = strings.ToLower(name)
		if t.tag == "" {
			out = append(out, token{text: "<"})
			src = raw + ">" + src
			continue
		}
		out = append(out, t)
		if !t.closing && (t.tag == "script" || t.tag == "style" || t.tag == "noscript" || t.tag == "template" || t.tag == "textarea" || t.tag == "title") {
			closeTag := "</" + t.tag
			k := strings.Index(strings.ToLower(src), closeTag)
			if k < 0 {
				return out
			}
			out = append(out, token{text: src[:k], tag: "#raw"})
			src = src[k:]
		}
	}
	return out
}

var skipped = map[string]bool{"script": true, "style": true, "noscript": true, "template": true, "head": true, "svg": true, "iframe": true, "title": true, "textarea": true, "select": true, "button": false}
var blocks = map[string]bool{"p": true, "div": true, "section": true, "article": true, "main": true, "header": true, "footer": true, "nav": true, "aside": true,
	"ul": true, "ol": true, "table": true, "tr": true, "blockquote": true, "form": true, "figure": true, "figcaption": true, "dl": true, "dt": true, "dd": true, "body": true, "html": true}

var spaces = regexp.MustCompile(`[ \t\r\n\f]+`)
var blankLines = regexp.MustCompile(`\n{3,}`)

type writer struct {
	b        strings.Builder
	markdown bool
	base     *url.URL
	pre      int
	links    []string
	listKind []string
	listN    []int
}

func (w *writer) newline(n int) {
	s := w.b.String()
	have := len(s) - len(strings.TrimRight(s, "\n"))
	if len(s) == 0 {
		return
	}
	// Trim trailing spaces before a break.
	if trimmed := strings.TrimRight(s, " "); len(trimmed) != len(s) {
		w.b.Reset()
		w.b.WriteString(trimmed)
	}
	for ; have < n; have++ {
		w.b.WriteByte('\n')
	}
}

func (w *writer) text(s string) {
	s = html.UnescapeString(s)
	if w.pre > 0 {
		w.b.WriteString(s)
		return
	}
	s = spaces.ReplaceAllString(s, " ")
	cur := w.b.String()
	if strings.HasSuffix(cur, "\n") || cur == "" || strings.HasSuffix(cur, " ") {
		s = strings.TrimLeft(s, " ")
	}
	if s == "" {
		return
	}
	if w.markdown {
		s = escapeMD(s)
	}
	w.b.WriteString(s)
}

var mdSpecial = strings.NewReplacer("\\", "\\\\", "*", "\\*", "_", "\\_", "`", "\\`", "[", "\\[", "]", "\\]")

func escapeMD(s string) string { return mdSpecial.Replace(s) }

func (w *writer) resolve(ref string) string {
	ref = strings.TrimSpace(ref)
	if w.base == nil || ref == "" {
		return ref
	}
	u, err := w.base.Parse(ref)
	if err != nil {
		return ref
	}
	return u.String()
}

func (w *writer) write(m string) {
	if w.markdown {
		w.b.WriteString(m)
	}
}

func render(src, base string, markdown bool) string {
	w := &writer{markdown: markdown}
	if u, err := url.Parse(base); err == nil && u.IsAbs() {
		w.base = u
	}
	skip := 0
	for _, t := range tokenize(src) {
		if t.tag == "#raw" {
			continue
		}
		if t.tag == "" {
			if skip == 0 {
				w.text(t.text)
			}
			continue
		}
		if skipped[t.tag] {
			if t.closing {
				skip = max(0, skip-1)
			} else {
				skip++
			}
			continue
		}
		if skip > 0 {
			continue
		}
		w.tag(t)
	}
	out := blankLines.ReplaceAllString(w.b.String(), "\n\n")
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.TrimSpace(strings.Join(lines, "\n")) + "\n"
}

func (w *writer) tag(t token) {
	switch t.tag {
	case "h1", "h2", "h3", "h4", "h5", "h6":
		w.newline(2)
		if !t.closing {
			w.write(strings.Repeat("#", int(t.tag[1]-'0')) + " ")
		}
	case "br":
		if w.markdown && w.pre == 0 {
			w.b.WriteString("\\")
		}
		w.b.WriteByte('\n')
	case "hr":
		w.newline(2)
		w.write("---")
		w.newline(2)
	case "pre":
		if t.closing {
			w.pre = max(0, w.pre-1)
			w.newline(1)
			w.write("```")
			w.newline(2)
		} else {
			w.newline(2)
			w.write("```\n")
			w.pre++
		}
	case "code", "kbd", "samp":
		if w.pre == 0 {
			w.write("`")
		}
	case "strong", "b":
		w.write("**")
	case "em", "i":
		w.write("*")
	case "a":
		if !w.markdown {
			return
		}
		if t.closing {
			if n := len(w.links); n > 0 {
				href := w.links[n-1]
				w.links = w.links[:n-1]
				if href != "" {
					w.b.WriteString("](" + href + ")")
				}
			}
			return
		}
		href := w.resolve(t.attrs["href"])
		if strings.HasPrefix(strings.ToLower(href), "javascript:") {
			href = ""
		}
		w.links = append(w.links, href)
		if href != "" {
			w.b.WriteString("[")
		}
	case "img":
		alt := t.attrs["alt"]
		if w.markdown {
			if src := w.resolve(t.attrs["src"]); src != "" && !strings.HasPrefix(src, "data:") {
				w.b.WriteString("![" + escapeMD(alt) + "](" + src + ")")
			}
		} else if alt != "" {
			w.text(alt)
		}
	case "ul", "ol":
		if t.closing {
			if n := len(w.listKind); n > 0 {
				w.listKind, w.listN = w.listKind[:n-1], w.listN[:n-1]
			}
		} else {
			w.listKind, w.listN = append(w.listKind, t.tag), append(w.listN, 0)
		}
		w.newline(2)
	case "li":
		w.newline(1)
		if t.closing {
			return
		}
		depth := len(w.listKind)
		if depth == 0 {
			w.write("- ")
			if !w.markdown {
				w.b.WriteString("- ")
			}
			return
		}
		indent := strings.Repeat("  ", depth-1)
		marker := "- "
		if w.listKind[depth-1] == "ol" {
			w.listN[depth-1]++
			marker = itoa(w.listN[depth-1]) + ". "
		}
		w.b.WriteString(indent + marker)
	case "td", "th":
		if !t.closing {
			w.b.WriteString(" ")
		}
	case "blockquote":
		w.newline(2)
		if !t.closing {
			w.write("> ")
		}
	default:
		if blocks[t.tag] {
			w.newline(2)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// Markdown converts an HTML document to Markdown, resolving links against base.
func Markdown(src, base string) string { return render(src, base, true) }

// Text returns an HTML document's readable text.
func Text(src string) string { return render(src, "", false) }
