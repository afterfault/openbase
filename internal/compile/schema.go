// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package compile

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
)

// Schema is the subset of JSON Schema compiled functions use for their
// inputs and outputs and for recorded response shapes.
type Schema struct {
	Type        string             `json:"type,omitempty"`
	Properties  map[string]*Schema `json:"properties,omitempty"`
	Required    []string           `json:"required,omitempty"`
	Items       *Schema            `json:"items,omitempty"`
	Format      string             `json:"format,omitempty"`
	Description string             `json:"description,omitempty"`
	Default     any                `json:"default,omitempty"`
}

// Limits on inferred shapes, so a large response gives a bounded schema.
const (
	maxDepth      = 12
	maxProperties = 200
	maxSamples    = 20
)

// Infer is the shape of a JSON value: every object key a sample has, keys
// with non-null values required; arrays by the union of their first items.
func Infer(v any) *Schema { return infer(v, 0) }

func infer(v any, depth int) *Schema {
	switch x := v.(type) {
	case nil:
		return &Schema{Type: "null"}
	case bool:
		return &Schema{Type: "boolean"}
	case float64:
		if x == math.Trunc(x) {
			return &Schema{Type: "integer"}
		}
		return &Schema{Type: "number"}
	case json.Number:
		if _, err := x.Int64(); err == nil {
			return &Schema{Type: "integer"}
		}
		return &Schema{Type: "number"}
	case string:
		return &Schema{Type: "string"}
	case []any:
		s := &Schema{Type: "array"}
		if depth >= maxDepth {
			return s
		}
		for i, item := range x {
			if i == maxSamples {
				break
			}
			s.Items = merge(s.Items, infer(item, depth+1))
		}
		return s
	case map[string]any:
		s := &Schema{Type: "object"}
		if depth >= maxDepth {
			return s
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		s.Properties = map[string]*Schema{}
		for _, k := range keys {
			if len(s.Properties) == maxProperties {
				break
			}
			s.Properties[k] = infer(x[k], depth+1)
			if x[k] != nil {
				s.Required = append(s.Required, k)
			}
		}
		return s
	}
	return &Schema{}
}

// merge unites two shapes of the same place: properties of either, required
// only when both require them.
func merge(a, b *Schema) *Schema {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case a.Type == "null":
		return b
	case b.Type == "null":
		return a
	case a.Type != b.Type:
		if (a.Type == "integer" && b.Type == "number") || (a.Type == "number" && b.Type == "integer") {
			return &Schema{Type: "number"}
		}
		return &Schema{} // any
	}
	out := &Schema{Type: a.Type}
	if a.Type == "array" {
		out.Items = merge(a.Items, b.Items)
	}
	if a.Type == "object" {
		out.Properties = map[string]*Schema{}
		for k, v := range a.Properties {
			out.Properties[k] = merge(v, b.Properties[k])
		}
		for k, v := range b.Properties {
			if _, ok := out.Properties[k]; !ok {
				out.Properties[k] = v
			}
		}
		req := map[string]bool{}
		for _, k := range b.Required {
			req[k] = true
		}
		for _, k := range a.Required {
			if req[k] {
				out.Required = append(out.Required, k)
			}
		}
	}
	return out
}

// Check lists where a value does not fit a shape: a required field that is
// missing or a value of another type. Extra fields and nulls are accepted,
// and integer and number are one type, so a shape keeps fitting while an
// API only adds to its answers. At most 20 problems are listed.
func Check(v any, s *Schema) []string {
	var out []string
	check(v, s, "", &out, 0)
	return out
}

func check(v any, s *Schema, path string, out *[]string, depth int) {
	if s == nil || s.Type == "" || v == nil || len(*out) >= 20 || depth > maxDepth {
		return
	}
	at := path
	if at == "" {
		at = "(root)"
	}
	got := typeOf(v)
	want := s.Type
	if want == "integer" {
		want = "number"
	}
	if got != want {
		*out = append(*out, fmt.Sprintf("%s is %s, expected %s", at, got, want))
		return
	}
	switch x := v.(type) {
	case map[string]any:
		for _, k := range s.Required {
			if _, ok := x[k]; !ok {
				*out = append(*out, fmt.Sprintf("%s is missing", join(path, k)))
				if len(*out) >= 20 {
					return
				}
			}
		}
		keys := make([]string, 0, len(s.Properties))
		for k := range s.Properties {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if val, ok := x[k]; ok {
				check(val, s.Properties[k], join(path, k), out, depth+1)
			}
		}
	case []any:
		for i, item := range x {
			if i == 50 {
				break
			}
			check(item, s.Items, path+"[]", out, depth+1)
		}
	}
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func typeOf(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64, json.Number, int, int64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "unknown"
}

// Paths lists the field paths of a shape (a.b, items[].price), for a
// repair prompt and for checking a map against a fresh answer.
func Paths(s *Schema) []string {
	var out []string
	var walk func(s *Schema, p string, depth int)
	walk = func(s *Schema, p string, depth int) {
		if s == nil || depth > maxDepth || len(out) >= 400 {
			return
		}
		switch s.Type {
		case "object":
			keys := make([]string, 0, len(s.Properties))
			for k := range s.Properties {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				q := join(p, k)
				out = append(out, q)
				walk(s.Properties[k], q, depth+1)
			}
		case "array":
			walk(s.Items, p+"[]", depth+1)
		}
	}
	walk(s, "", 0)
	return out
}

// splitPath turns items[].price into ["items", "[]", "price"].
func splitPath(p string) []string {
	var out []string
	for _, part := range strings.Split(p, ".") {
		for strings.HasSuffix(part, "[]") {
			name := strings.TrimSuffix(part, "[]")
			if name != "" {
				out = append(out, name)
			}
			out = append(out, "[]")
			part = ""
		}
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// ValidPath reports whether p is a field path Paths could list.
func ValidPath(p string) bool {
	if p == "" || len(p) > 300 || strings.Contains(p, "..") {
		return false
	}
	for _, seg := range splitPath(p) {
		if seg == "" {
			return false
		}
	}
	return true
}

// ApplyMap copies, for each output path, the value at its response path,
// so an answer whose fields were renamed or moved keeps the output's
// shape. Both paths must go through the same arrays: items[].price from
// items[].cost, or data.total from summary.total.
func ApplyMap(v any, m map[string]string) any {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, out := range keys {
		v = remap(v, splitPath(out), splitPath(m[out]))
	}
	return v
}

func remap(v any, dst, src []string) any {
	// Walk the shared prefix; arrays fan out.
	if len(dst) > 0 && len(src) > 0 && dst[0] == src[0] && (len(dst) > 1 && len(src) > 1) {
		if dst[0] == "[]" {
			list, ok := v.([]any)
			if !ok {
				return v
			}
			for i := range list {
				list[i] = remap(list[i], dst[1:], src[1:])
			}
			return list
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return v
		}
		if child, ok := obj[dst[0]]; ok {
			obj[dst[0]] = remap(child, dst[1:], src[1:])
		}
		return obj
	}
	val, ok := get(v, src)
	if !ok {
		return v
	}
	return set(v, dst, val)
}

func get(v any, path []string) (any, bool) {
	for _, seg := range path {
		if seg == "[]" {
			return nil, false // a value from inside an array needs a shared [] prefix
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = obj[seg]; !ok {
			return nil, false
		}
	}
	return v, true
}

func set(v any, path []string, val any) any {
	if len(path) == 0 {
		return val
	}
	if path[0] == "[]" {
		return v
	}
	obj, ok := v.(map[string]any)
	if !ok {
		if v != nil {
			return v
		}
		obj = map[string]any{}
	}
	obj[path[0]] = set(obj[path[0]], path[1:], val)
	return obj
}
