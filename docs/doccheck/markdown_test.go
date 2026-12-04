// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package doccheck

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode"
)

// repoRoot is the repository root, relative to this package.
const repoRoot = "../.."

// block is one fenced code block of a Markdown file.
type block struct {
	file string // path from the repository root, with forward slashes
	line int    // line of the opening fence, 1-based
	lang string // the fence's info string, first word
	body []string
}

// doc is one parsed Markdown file.
type doc struct {
	path   string   // from the repository root, forward slashes
	lines  []string // every line
	inCode []bool   // line is inside a fence or is a fence line
	blocks []block
}

// docFiles lists README.md and every Markdown file under docs/.
func docFiles(t *testing.T) []string {
	t.Helper()
	files := []string{"README.md"}
	err := filepath.WalkDir(filepath.Join(repoRoot, "docs"), func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, ".md") {
			rel, err := filepath.Rel(repoRoot, p)
			if err != nil {
				return err
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	return files
}

func parseDoc(t *testing.T, path string) *doc {
	t.Helper()
	f, err := os.Open(filepath.Join(repoRoot, filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	d := &doc{path: path}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		d.lines = append(d.lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	d.inCode = make([]bool, len(d.lines))
	var cur *block
	fence := ""
	for i, l := range d.lines {
		trim := strings.TrimLeft(l, " ")
		if cur == nil {
			if f := fenceOf(trim); f != "" && len(l)-len(trim) < 4 {
				fence = f
				info := strings.Fields(strings.TrimPrefix(trim, f))
				cur = &block{file: path, line: i + 1}
				if len(info) > 0 {
					cur.lang = strings.ToLower(info[0])
				}
				d.inCode[i] = true
			}
			continue
		}
		d.inCode[i] = true
		if strings.HasPrefix(trim, fence) && strings.TrimSpace(strings.TrimLeft(trim, fence[:1])) == "" {
			d.blocks = append(d.blocks, *cur)
			cur = nil
			continue
		}
		cur.body = append(cur.body, l)
	}
	if cur != nil {
		t.Errorf("%s:%d: code fence never closed", path, cur.line)
	}
	return d
}

// fenceOf returns the fence a line opens (three or more backticks or tildes).
func fenceOf(s string) string {
	for _, c := range []string{"`", "~"} {
		n := 0
		for n < len(s) && s[n:n+1] == c {
			n++
		}
		if n >= 3 {
			return strings.Repeat(c, n)
		}
	}
	return ""
}

func isShell(lang string) bool {
	switch lang {
	case "sh", "bash", "shell", "console", "zsh":
		return true
	}
	return false
}

// logicalLines joins backslash continuations and drops comment-only lines.
func logicalLines(body []string) []string {
	var out []string
	cur := ""
	for _, l := range body {
		t := strings.TrimRight(l, " \t")
		if strings.HasSuffix(t, "\\") {
			cur += strings.TrimSuffix(t, "\\") + " "
			continue
		}
		cur += t
		if s := strings.TrimSpace(cur); s != "" && !strings.HasPrefix(s, "#") {
			out = append(out, s)
		}
		cur = ""
	}
	if strings.TrimSpace(cur) != "" {
		out = append(out, strings.TrimSpace(cur))
	}
	return out
}

// token is one shell word; quoted says it had quotes (so it is never a flag).
type token struct {
	s      string
	quoted bool
	op     bool // an operator: | || && ; > >> < $( ) and the like
}

// shellTokens splits a line into words, keeping quoted text together and
// stopping at an unquoted # comment.
func shellTokens(line string) []token {
	var out []token
	var b strings.Builder
	quoted, have := false, false
	flush := func() {
		if have {
			out = append(out, token{s: b.String(), quoted: quoted})
		}
		b.Reset()
		quoted, have = false, false
	}
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\'' || c == '"':
			j := i + 1
			for j < len(rs) && rs[j] != c {
				if c == '"' && rs[j] == '\\' && j+1 < len(rs) {
					j++
				}
				j++
			}
			if j > len(rs) {
				j = len(rs)
			}
			end := j
			if end > len(rs) {
				end = len(rs)
			}
			b.WriteString(string(rs[i+1 : end]))
			quoted, have = true, true
			i = j
		case c == '#' && !have:
			flush()
			return out
		case unicode.IsSpace(c):
			flush()
		case strings.ContainsRune("|&;<>()", c):
			flush()
			op := string(c)
			for i+1 < len(rs) && strings.ContainsRune("|&>", rs[i+1]) && strings.ContainsRune("|&>", c) {
				i++
				op += string(rs[i])
			}
			out = append(out, token{s: op, op: true})
		case c == '$' && i+1 < len(rs) && rs[i+1] == '(':
			flush()
			out = append(out, token{s: "$(", op: true})
			i++
		default:
			b.WriteRune(c)
			have = true
		}
	}
	flush()
	return out
}

// inlineCode returns the inline code spans of a line outside fences.
var inlineCodeRe = regexp.MustCompile("`+([^`]+)`+")
