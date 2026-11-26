package connect

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// This file edits JSON and JSONC (JSON with comments and trailing commas, as
// VS Code, Zed and others write it) at the text level: only the bytes of the
// one server entry change, so comments, key order, formatting and every other
// server stay as they were.

// member is one "key": value pair of an object, as byte offsets into the file.
type member struct {
	key              string
	keyStart         int
	valStart, valEnd int
	obj              *object // the value, when it is an object
	comma            int     // offset of the comma after the value, or -1
}

type object struct {
	open, close int
	members     []member
}

func (o *object) find(key string) (int, error) {
	at := -1
	for i, m := range o.members {
		if m.key == key {
			if at >= 0 {
				return 0, fmt.Errorf("%q appears twice", key)
			}
			at = i
		}
	}
	return at, nil
}

type scanner struct {
	src []byte
	pos int
}

var errEOF = errors.New("unexpected end of file")

// skip passes whitespace and comments.
func (s *scanner) skip() error {
	for s.pos < len(s.src) {
		c := s.src[s.pos]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			s.pos++
		case c == '/' && s.pos+1 < len(s.src) && s.src[s.pos+1] == '/':
			for s.pos < len(s.src) && s.src[s.pos] != '\n' {
				s.pos++
			}
		case c == '/' && s.pos+1 < len(s.src) && s.src[s.pos+1] == '*':
			end := bytes.Index(s.src[s.pos+2:], []byte("*/"))
			if end < 0 {
				return errors.New("unterminated /* comment")
			}
			s.pos += end + 4
		default:
			return nil
		}
	}
	return nil
}

func (s *scanner) str() (string, error) {
	start := s.pos
	s.pos++ // opening quote
	for s.pos < len(s.src) {
		switch s.src[s.pos] {
		case '\\':
			s.pos += 2
		case '"':
			s.pos++
			var v string
			if err := json.Unmarshal(s.src[start:s.pos], &v); err != nil {
				return "", err
			}
			return v, nil
		default:
			s.pos++
		}
	}
	return "", errEOF
}

// value parses one value and returns its span; objects keep their members.
func (s *scanner) value() (start, end int, o *object, err error) {
	if err = s.skip(); err != nil {
		return
	}
	if s.pos >= len(s.src) {
		err = errEOF
		return
	}
	start = s.pos
	switch s.src[s.pos] {
	case '{':
		o, err = s.object()
	case '[':
		err = s.array()
	case '"':
		_, err = s.str()
	default:
		for s.pos < len(s.src) && bytes.IndexByte([]byte(",]} \t\r\n/"), s.src[s.pos]) < 0 {
			s.pos++
		}
		if s.pos == start {
			err = fmt.Errorf("unexpected %q", s.src[s.pos])
		}
	}
	end = s.pos
	return
}

func (s *scanner) array() error {
	s.pos++
	for {
		if err := s.skip(); err != nil {
			return err
		}
		if s.pos >= len(s.src) {
			return errEOF
		}
		if s.src[s.pos] == ']' {
			s.pos++
			return nil
		}
		if _, _, _, err := s.value(); err != nil {
			return err
		}
		if err := s.skip(); err != nil {
			return err
		}
		if s.pos < len(s.src) && s.src[s.pos] == ',' {
			s.pos++
		}
	}
}

func (s *scanner) object() (*object, error) {
	o := &object{open: s.pos}
	s.pos++
	for {
		if err := s.skip(); err != nil {
			return nil, err
		}
		if s.pos >= len(s.src) {
			return nil, errEOF
		}
		if s.src[s.pos] == '}' {
			o.close = s.pos
			s.pos++
			return o, nil
		}
		if s.src[s.pos] != '"' {
			return nil, fmt.Errorf("expected a key at offset %d", s.pos)
		}
		m := member{keyStart: s.pos, comma: -1}
		key, err := s.str()
		if err != nil {
			return nil, err
		}
		m.key = key
		if err = s.skip(); err != nil {
			return nil, err
		}
		if s.pos >= len(s.src) || s.src[s.pos] != ':' {
			return nil, fmt.Errorf("expected ':' after %q", key)
		}
		s.pos++
		if m.valStart, m.valEnd, m.obj, err = s.value(); err != nil {
			return nil, err
		}
		if err = s.skip(); err != nil {
			return nil, err
		}
		if s.pos < len(s.src) && s.src[s.pos] == ',' {
			m.comma = s.pos
			s.pos++
		}
		o.members = append(o.members, m)
	}
}

// blank returns the file with comments and trailing commas replaced by
// spaces, so offsets in parse errors still point into the original.
func blank(src []byte) []byte {
	out := bytes.Clone(src)
	lastComma := -1
	for i := 0; i < len(out); i++ {
		c := out[i]
		switch {
		case c == '"':
			lastComma = -1
			for i++; i < len(out) && out[i] != '"'; i++ {
				if out[i] == '\\' {
					i++
				}
			}
		case c == '/' && i+1 < len(out) && out[i+1] == '/':
			for ; i < len(out) && out[i] != '\n'; i++ {
				out[i] = ' '
			}
		case c == '/' && i+1 < len(out) && out[i+1] == '*':
			for ; i < len(out) && (out[i] != '*' || i+1 >= len(out) || out[i+1] != '/'); i++ {
				if out[i] != '\n' {
					out[i] = ' '
				}
			}
			if i+1 < len(out) {
				out[i], out[i+1] = ' ', ' '
				i++
			}
		case c == ',':
			lastComma = i
		case c == '}' || c == ']':
			if lastComma >= 0 {
				out[lastComma] = ' '
			}
			lastComma = -1
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
		default:
			lastComma = -1
		}
	}
	if bytes.HasPrefix(out, bom) {
		copy(out, "   ")
	}
	return out
}

var bom = []byte("\xEF\xBB\xBF")

// parseJSONC checks the file is a JSON (or JSONC) object and returns its
// top-level object. An empty file counts as {}.
func parseJSONC(src []byte) (*object, error) {
	b := blank(src)
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, nil
	}
	var top any
	if err := json.Unmarshal(b, &top); err != nil {
		var se *json.SyntaxError
		if errors.As(err, &se) {
			line, col := position(src, int(se.Offset))
			return nil, fmt.Errorf("not valid JSON at line %d, column %d: %s", line, col, se.Error())
		}
		return nil, fmt.Errorf("not valid JSON: %w", err)
	}
	if _, ok := top.(map[string]any); !ok {
		return nil, errors.New("the top level is not a JSON object")
	}
	s := &scanner{src: src}
	if bytes.HasPrefix(src, bom) {
		s.pos = len(bom)
	}
	_, _, o, err := s.value()
	if err == nil {
		err = s.skip()
	}
	if err == nil && s.pos < len(src) {
		err = errors.New("unexpected text after the top-level object")
	}
	if err != nil {
		line, col := position(src, s.pos)
		return nil, fmt.Errorf("not valid JSON at line %d, column %d: %w", line, col, err)
	}
	return o, nil
}

func position(src []byte, off int) (line, col int) {
	if off > len(src) {
		off = len(src)
	}
	line = 1 + bytes.Count(src[:off], []byte("\n"))
	col = off - bytes.LastIndexByte(src[:off], '\n')
	return line, col
}

// lineIndent returns the whitespace before pos on its line, and whether only
// whitespace precedes pos there.
func lineIndent(src []byte, pos int) (string, bool) {
	start := bytes.LastIndexByte(src[:pos], '\n') + 1
	pre := src[start:pos]
	if len(bytes.TrimLeft(pre, " \t")) != 0 {
		return "", false
	}
	return string(pre), true
}

// indents returns the indentation of o's members and of its closing brace.
func indents(src []byte, o *object, parent, unit string) (inner, closing string) {
	inner, closing = parent+unit, parent
	if len(o.members) > 0 {
		if in, ok := lineIndent(src, o.members[0].keyStart); ok {
			inner = in
		}
	}
	if c, ok := lineIndent(src, o.close); ok {
		closing = c
	}
	return inner, closing
}

// unitOf guesses the file's indentation step from its first member.
func unitOf(src []byte, top *object) string {
	if top != nil && len(top.members) > 0 {
		if in, ok := lineIndent(src, top.members[0].keyStart); ok && in != "" {
			return in
		}
	}
	return "  "
}

func render(v any, prefix, unit string) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, bytes.TrimSpace(buf.Bytes()), prefix, unit); err != nil {
		return "", err
	}
	return out.String(), nil
}

func splice(src []byte, from, to int, text string) []byte {
	out := make([]byte, 0, len(src)+len(text))
	out = append(out, src[:from]...)
	out = append(out, text...)
	return append(out, src[to:]...)
}

// insert adds "key": value as the last member of o.
func insert(src []byte, o *object, key string, value any, parent, unit string) ([]byte, error) {
	inner, closing := indents(src, o, parent, unit)
	k, err := render(key, "", unit)
	if err != nil {
		return nil, err
	}
	v, err := render(value, inner, unit)
	if err != nil {
		return nil, err
	}
	m := k + ": " + v
	if len(o.members) == 0 {
		if len(bytes.TrimSpace(src[o.open+1:o.close])) == 0 {
			return splice(src, o.open+1, o.close, "\n"+inner+m+"\n"+closing), nil
		}
		return splice(src, o.open+1, o.open+1, "\n"+inner+m), nil
	}
	last := o.members[len(o.members)-1]
	if last.comma >= 0 { // the file uses trailing commas; keep doing so
		return splice(src, last.comma+1, last.comma+1, "\n"+inner+m+","), nil
	}
	return splice(src, last.valEnd, last.valEnd, ",\n"+inner+m), nil
}

// remove deletes member i of o, with its comma and, when it sat on lines of
// its own, those lines.
func remove(src []byte, o *object, i int) []byte {
	m := o.members[i]
	if m.comma >= 0 {
		from, to := m.keyStart, m.comma+1
		if _, ok := lineIndent(src, m.keyStart); ok {
			from = bytes.LastIndexByte(src[:m.keyStart], '\n') + 1
			rest := src[to:]
			if nl := bytes.IndexByte(rest, '\n'); nl >= 0 && len(bytes.TrimSpace(rest[:nl])) == 0 {
				to += nl + 1
			}
		}
		return splice(src, from, to, "")
	}
	if i > 0 {
		return splice(src, o.members[i-1].comma, m.valEnd, "")
	}
	return splice(src, o.open+1, o.close, "")
}

// setJSON sets or (with value nil) removes root[key][name] in a JSON or JSONC
// file. It refuses files it cannot edit safely instead of rewriting them.
func setJSON(src []byte, key, name string, value any) ([]byte, error) {
	top, err := parseJSONC(src)
	if err != nil {
		return nil, err
	}
	if top == nil {
		if value == nil {
			return src, nil
		}
		v, err := render(obj{{key, obj{{name, value}}}}, "", "  ")
		return []byte(v + "\n"), err
	}
	unit := unitOf(src, top)
	i, err := top.find(key)
	if err != nil {
		return nil, err
	}
	if i < 0 {
		if value == nil {
			return src, nil
		}
		return insert(src, top, key, obj{{name, value}}, "", unit)
	}
	servers := top.members[i]
	if servers.obj == nil {
		if string(bytes.TrimSpace(src[servers.valStart:servers.valEnd])) == "null" && value != nil {
			v, err := render(obj{{name, value}}, memberIndent(src, servers), unit)
			if err != nil {
				return nil, err
			}
			return splice(src, servers.valStart, servers.valEnd, v), nil
		}
		return nil, fmt.Errorf("%q is not an object", key)
	}
	j, err := servers.obj.find(name)
	if err != nil {
		return nil, fmt.Errorf("in %q: %w", key, err)
	}
	parent := memberIndent(src, servers)
	if j < 0 {
		if value == nil {
			return src, nil
		}
		return insert(src, servers.obj, name, value, parent, unit)
	}
	if value == nil {
		return remove(src, servers.obj, j), nil
	}
	m := servers.obj.members[j]
	in, ok := lineIndent(src, m.keyStart)
	if !ok {
		in = parent + unit
	}
	v, err := render(value, in, unit)
	if err != nil {
		return nil, err
	}
	return splice(src, m.valStart, m.valEnd, v), nil
}

// memberIndent is the indentation of the line the member's key is on.
func memberIndent(src []byte, m member) string {
	start := bytes.LastIndexByte(src[:m.keyStart], '\n') + 1
	end := start
	for end < m.keyStart && (src[end] == ' ' || src[end] == '\t') {
		end++
	}
	return string(src[start:end])
}

// getJSON returns root[key][name] decoded, or nil when it is absent.
func getJSON(src []byte, key, name string) (map[string]any, error) {
	if _, err := parseJSONC(src); err != nil {
		return nil, err
	}
	b := blank(src)
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, nil
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(b, &root); err != nil {
		return nil, err
	}
	raw, ok := root[key]
	if !ok || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	var servers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &servers); err != nil {
		return nil, fmt.Errorf("%q is not an object", key)
	}
	entry, ok := servers[name]
	if !ok {
		return nil, nil
	}
	var out map[string]any
	if err := json.Unmarshal(entry, &out); err != nil {
		return nil, fmt.Errorf("%s.%s is not an object", key, name)
	}
	return out, nil
}

// obj is a JSON object that keeps its key order.
type obj []kv

type kv struct {
	k string
	v any
}

func (o obj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, e := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		for j, x := range []any{e.k, e.v} {
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(x); err != nil {
				return nil, err
			}
			b.Write(bytes.TrimSpace(buf.Bytes()))
			if j == 0 {
				b.WriteByte(':')
			}
		}
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}
