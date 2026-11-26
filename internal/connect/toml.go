package connect

import (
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
func (e tomlEntry) text(table, name string) string {
	var b strings.Builder
	head := table + "." + tomlKey(name)
	fmt.Fprintf(&b, "[%s]\n", head)
	if e.URL != "" {
		fmt.Fprintf(&b, "url = %s\n", tomlString(e.URL))
		if len(e.Headers) > 0 {
			var parts []string
			for _, k := range sortedKeys(e.Headers) {
				parts = append(parts, tomlString(k)+" = "+tomlString(e.Headers[k]))
			}
			fmt.Fprintf(&b, "http_headers = { %s }\n", strings.Join(parts, ", "))
		}
		return b.String()
	}
	fmt.Fprintf(&b, "command = %s\n", tomlString(e.Command))
	args := make([]string, len(e.Args))
	for i, a := range e.Args {
		args[i] = tomlString(a)
	}
	fmt.Fprintf(&b, "args = [%s]\n", strings.Join(args, ", "))
	if len(e.Env) > 0 {
		fmt.Fprintf(&b, "\n[%s.env]\n", head)
		for _, k := range sortedKeys(e.Env) {
			fmt.Fprintf(&b, "%s = %s\n", tomlKey(k), tomlString(e.Env[k]))
		}
	}
	return b.String()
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

func splitKey(path string) []string {
	var parts []string
	for _, p := range strings.Split(path, ".") {
		p = strings.TrimSpace(p)
		if len(p) >= 2 && (p[0] == '"' && p[len(p)-1] == '"' || p[0] == '\'' && p[len(p)-1] == '\'') {
			p = p[1 : len(p)-1]
		}
		parts = append(parts, p)
	}
	return parts
}

// setTOML sets or (with e nil) removes [table.name] in a TOML file. Other
// tables, comments and formatting are kept; the entry's own tables are
// removed and, when setting, written again at the end of the file.
func setTOML(src []byte, table, name string, e *tomlEntry) ([]byte, error) {
	before, err := getTOML(src, table, name)
	if err != nil {
		return nil, err
	}
	if e != nil && before != nil && reflect.DeepEqual(normalize(before), normalize(e.asMap())) {
		return src, nil
	}
	if e == nil && before == nil {
		return src, nil
	}
	lines := strings.SplitAfter(string(src), "\n")
	var out []string
	inEntry := false
	for _, l := range lines {
		trimmed := strings.TrimSpace(l)
		if strings.HasPrefix(trimmed, "[") {
			inEntry = false
			if m := header.FindStringSubmatch(strings.TrimRight(l, "\r\n")); m != nil && !strings.HasPrefix(trimmed, "[[") {
				p := splitKey(m[1])
				inEntry = len(p) >= 2 && p[0] == table && p[1] == name
			}
		}
		if !inEntry {
			out = append(out, l)
		}
	}
	text := strings.TrimRight(strings.Join(out, ""), "\n")
	if after, err := getTOML([]byte(text), table, name); err != nil {
		return nil, err
	} else if after != nil {
		return nil, fmt.Errorf("%s.%s is defined inline or with dotted keys, which openbase connect does not edit; change it by hand", table, name)
	}
	if e != nil {
		if text != "" {
			text += "\n\n"
		}
		text += e.text(table, name)
	} else if text != "" {
		text += "\n"
	}
	got, err := getTOML([]byte(text), table, name)
	if err != nil {
		return nil, fmt.Errorf("the edited file would not be valid TOML (%w); nothing was changed", err)
	}
	if e != nil && !reflect.DeepEqual(normalize(got), normalize(e.asMap())) {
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
