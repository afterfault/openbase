// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package connect

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// tomlEntry is a server table for Codex's config.toml.
type tomlEntry struct {
	Command string
	Args    []string
	Env     map[string]string
	URL     string
	Headers map[string]string
}

func (e tomlEntry) asMap() map[string]any {
	m := map[string]any{}
	if e.URL != "" {
		m["url"] = e.URL
		if len(e.Headers) > 0 {
			h := map[string]any{}
			for k, v := range e.Headers {
				h[k] = v
			}
			m["http_headers"] = h
		}
		return m
	}
	m["command"] = e.Command
	args := make([]any, len(e.Args))
	for i, a := range e.Args {
		args[i] = a
	}
	m["args"] = args
	if len(e.Env) > 0 {
		env := map[string]any{}
		for k, v := range e.Env {
			env[k] = v
		}
		m["env"] = env
	}
	return m
}

func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString("\\\"")
		case r == '\\':
			b.WriteString("\\\\")
		case r == '\n':
			b.WriteString("\\n")
		case r == '\t':
			b.WriteString("\\t")
		case r == '\r':
			b.WriteString("\\r")
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\u%04X", r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func tomlKey(k string) string {
	if bareKey.MatchString(k) {
		return k
	}
	return tomlString(k)
}

var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// text renders the entry as [table] blocks.
func (e tomlEntry) text(table, name string) string { return e.block(table, name, "\n") }

func (e tomlEntry) block(table, name, eol string) string {
	head := table + "." + tomlKey(name)
	s := "[" + head + "]" + eol + e.keyLines(eol)
	if sub := e.subtables(head, eol); sub != "" {
		s += eol + sub
	}
	return s
}

// keyLines are the entry's own keys, the lines under its header.
func (e tomlEntry) keyLines(eol string) string {
	var b strings.Builder
	if e.URL != "" {
		fmt.Fprintf(&b, "url = %s%s", tomlString(e.URL), eol)
		if len(e.Headers) > 0 {
			var parts []string
			for _, k := range sortedKeys(e.Headers) {
				parts = append(parts, tomlString(k)+" = "+tomlString(e.Headers[k]))
			}
			fmt.Fprintf(&b, "http_headers = { %s }%s", strings.Join(parts, ", "), eol)
		}
		return b.String()
	}
	fmt.Fprintf(&b, "command = %s%s", tomlString(e.Command), eol)
	args := make([]string, len(e.Args))
	for i, a := range e.Args {
		args[i] = tomlString(a)
	}
	fmt.Fprintf(&b, "args = [%s]%s", strings.Join(args, ", "), eol)
	return b.String()
}

// subtables is the [head.env] table, or "".
func (e tomlEntry) subtables(head, eol string) string {
	if e.URL != "" || len(e.Env) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[%s.env]%s", head, eol)
	for _, k := range sortedKeys(e.Env) {
		fmt.Fprintf(&b, "%s = %s%s", tomlKey(k), tomlString(e.Env[k]), eol)
	}
	return b.String()
}

// tomlOwned are the keys of a Codex server entry that openbase connect
// writes; the user's other keys (enabled, startup_timeout_sec, tools tables)
// are kept.
var tomlOwned = map[string]bool{"command": true, "args": true, "env": true, "url": true, "http_headers": true, "bearer_token_env_var": true}

// pick returns the keys of m that are owned (or, with owned false, the others).
func pick(m map[string]any, keys map[string]bool, owned bool) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		if keys[k] == owned {
			out[k] = v
		}
	}
	return out
}

// lineEnding is the file's line ending: CRLF when it has one, else LF.
func lineEnding(src []byte) string {
	if bytes.Contains(src, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

func parseTOML(src []byte) (map[string]any, error) {
	m := map[string]any{}
	if err := toml.Unmarshal(src, &m); err != nil {
		var de *toml.DecodeError
		if errors.As(err, &de) {
			row, col := de.Position()
			return nil, fmt.Errorf("not valid TOML at line %d, column %d: %s", row, col, de.Error())
		}
		return nil, fmt.Errorf("not valid TOML: %w", err)
	}
	return m, nil
}

func getTOML(src []byte, table, name string) (map[string]any, error) {
	m, err := parseTOML(src)
	if err != nil {
		return nil, err
	}
	t, ok := m[table]
	if !ok {
		return nil, nil
	}
	servers, ok := t.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%q is not a table", table)
	}
	e, ok := servers[name]
	if !ok {
		return nil, nil
	}
	entry, ok := e.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s.%s is not a table", table, name)
	}
	return entry, nil
}

// header matches a [table] line (not [[array]]) and captures its key path.
var header = regexp.MustCompile(`^\s*\[\s*([^\[\]]+?)\s*\]\s*(#.*)?$`)

// arrayHeader matches an [[array]] line.
var arrayHeader = regexp.MustCompile(`^\s*\[\[\s*([^\[\]]+?)\s*\]\]\s*(#.*)?$`)

// keyLine captures the first key of a key = value line.
var keyLine = regexp.MustCompile(`^\s*("(?:[^"\\]|\\.)*"|'[^']*'|[A-Za-z0-9_-]+)`)

func splitKey(path string) []string {
	var parts []string
	for _, p := range strings.Split(path, ".") {
		parts = append(parts, unquoteKey(strings.TrimSpace(p)))
	}
	return parts
}

func unquoteKey(p string) string {
	if len(p) >= 2 && (p[0] == '"' && p[len(p)-1] == '"' || p[0] == '\'' && p[len(p)-1] == '\'') {
		return p[1 : len(p)-1]
	}
	return p
}

// tomlSection is a header line and the lines up to the next header.
type tomlSection struct {
	head, end int // lines[head] is the header; -1 for the lines before the first
	path      []string
	array     bool
}

func tomlSections(lines []string) []tomlSection {
	secs := []tomlSection{{head: -1}}
	for i, l := range lines {
		t := strings.TrimRight(l, "\r\n")
		if m := arrayHeader.FindStringSubmatch(t); m != nil {
			secs = append(secs, tomlSection{head: i, path: splitKey(m[1]), array: true})
		} else if m := header.FindStringSubmatch(t); m != nil {
			secs = append(secs, tomlSection{head: i, path: splitKey(m[1])})
		}
	}
	for i := range secs {
		if i+1 < len(secs) {
			secs[i].end = secs[i+1].head
		} else {
			secs[i].end = len(lines)
		}
	}
	return secs
}

func blankOrComment(l string) bool {
	t := strings.TrimSpace(l)
	return t == "" || strings.HasPrefix(t, "#")
}

// depth follows brackets and multi-line strings through one line, so a value
// that spans lines is kept or dropped as a whole.
func depth(l string, open int, ml string) (int, string) {
	for i := 0; i < len(l); i++ {
		if ml != "" {
			j := strings.Index(l[i:], ml)
			if j < 0 {
				return open, ml
			}
			i += j + len(ml) - 1
			ml = ""
			continue
		}
		switch c := l[i]; {
		case c == '#':
			return open, ""
		case strings.HasPrefix(l[i:], `"""`) || strings.HasPrefix(l[i:], "'''"):
			ml = l[i : i+3]
			i += 2
		case c == '"':
			for i++; i < len(l) && l[i] != '"'; i++ {
				if l[i] == '\\' {
					i++
				}
			}
		case c == '\'':
			if j := strings.IndexByte(l[i+1:], '\''); j >= 0 {
				i += j + 1
			} else {
				i = len(l)
			}
		case c == '[' || c == '{':
			open++
		case c == ']' || c == '}':
			open--
		}
	}
	return open, ml
}

// userLines keeps the lines of an entry's table that set keys openbase
// connect does not own, with comments and blank lines.
func userLines(body []string) []string {
	var out []string
	drop, open, ml := false, 0, ""
	for _, l := range body {
		if open <= 0 && ml == "" {
			if blankOrComment(l) {
				out = append(out, l)
				continue
			}
			k := ""
			if m := keyLine.FindStringSubmatch(l); m != nil {
				k = unquoteKey(m[1])
			}
			drop = tomlOwned[k]
		}
		if !drop {
			out = append(out, l)
		}
		open, ml = depth(l, open, ml)
	}
	return out
}

func withEOL(l, eol string) string {
	if strings.HasSuffix(l, "\n") {
		return l
	}
	return l + eol
}

// editTOML rebuilds the file with the entry [table.name] removed (e nil) or
// set. Comment and blank lines at the end of one of the entry's tables come
// before the next header, so they belong to it and are kept.
func editTOML(lines []string, table, name string, e *tomlEntry, eol string) string {
	secs := tomlSections(lines)
	ours := func(s tomlSection) bool {
		return !s.array && len(s.path) >= 2 && s.path[0] == table && s.path[1] == name
	}
	hasMain, hasSub := false, false
	for _, s := range secs {
		if s.head >= 0 && ours(s) {
			if len(s.path) == 2 {
				hasMain = true
			} else if tomlOwned[s.path[2]] {
				hasSub = true
			}
		}
	}
	head := table + "." + tomlKey(name)
	var out []string
	subDone := false
	for _, s := range secs {
		if s.head < 0 || !ours(s) {
			out = append(out, lines[max(s.head, 0):s.end]...)
			continue
		}
		bodyEnd := s.end
		for bodyEnd > s.head+1 && blankOrComment(lines[bodyEnd-1]) {
			bodyEnd--
		}
		tail := lines[bodyEnd:s.end]
		dropped := func() {
			// Do not leave a second blank line where a table was taken out.
			for len(tail) > 0 && strings.TrimSpace(tail[0]) == "" && (len(out) == 0 || strings.TrimSpace(out[len(out)-1]) == "") {
				tail = tail[1:]
			}
		}
		switch {
		case e == nil || !hasMain && (len(s.path) == 2 || tomlOwned[s.path[2]]):
			dropped()
		case len(s.path) == 2:
			out = append(out, withEOL(lines[s.head], eol), e.keyLines(eol))
			if user := userLines(lines[s.head+1 : bodyEnd]); len(user) > 0 {
				user[len(user)-1] = withEOL(user[len(user)-1], eol)
				out = append(out, user...)
			}
			if sub := e.subtables(head, eol); sub != "" && !hasSub {
				out = append(out, eol, sub)
			}
		case tomlOwned[s.path[2]]:
			if sub := e.subtables(head, eol); sub != "" && !subDone {
				out = append(out, sub)
			} else {
				dropped()
			}
			subDone = true
		default: // the user's own table under the entry, like tools.NAME
			out = append(out, lines[s.head:bodyEnd]...)
		}
		out = append(out, tail...)
	}
	text := strings.TrimRight(strings.Join(out, ""), "\r\n")
	if e != nil && !hasMain {
		if text != "" {
			text += eol + eol
		}
		return text + e.block(table, name, eol)
	}
	if text != "" {
		text += eol
	}
	return text
}

// setTOML sets or (with e nil) removes [table.name] in a TOML file. Other
// tables, comments and formatting are kept, and so are the entry's keys that
// openbase connect does not own. The file's own line ending is used.
func setTOML(src []byte, table, name string, e *tomlEntry) ([]byte, error) {
	before, err := getTOML(src, table, name)
	if err != nil {
		return nil, err
	}
	if e != nil && before != nil && reflect.DeepEqual(normalize(pick(before, tomlOwned, true)), normalize(e.asMap())) {
		return src, nil
	}
	if e == nil && before == nil {
		return src, nil
	}
	eol := lineEnding(src)
	lines := strings.SplitAfter(string(src), "\n")
	if before != nil {
		if after, err := getTOML([]byte(editTOML(lines, table, name, nil, eol)), table, name); err != nil {
			return nil, err
		} else if after != nil {
			return nil, fmt.Errorf("%s.%s is defined inline or with dotted keys, which openbase connect does not edit; change it by hand", table, name)
		}
	}
	text := editTOML(lines, table, name, e, eol)
	got, err := getTOML([]byte(text), table, name)
	if err != nil {
		return nil, fmt.Errorf("the edited file would not be valid TOML (%w); nothing was changed", err)
	}
	if e == nil {
		if got != nil {
			return nil, errors.New("the entry would still be in the edited file; nothing was changed")
		}
		return []byte(text), nil
	}
	want := pick(before, tomlOwned, false)
	for k, v := range e.asMap() {
		want[k] = v
	}
	if !reflect.DeepEqual(normalize(got), normalize(want)) {
		return nil, errors.New("the edited file would not hold the expected entry; nothing was changed")
	}
	return []byte(text), nil
}

func normalize(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		switch x := v.(type) {
		case map[string]any:
			out[k] = normalize(x)
		case []any:
			s := make([]any, len(x))
			copy(s, x)
			out[k] = s
		default:
			out[k] = x
		}
	}
	return out
}
