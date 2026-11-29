// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package receipt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Limits on a document Parse accepts.
const (
	MaxDocument = 1 << 20
	maxDepth    = 32
	// maxSafeInt is the largest integer every JSON implementation reads
	// exactly (2^53 - 1); receipts carry no other numbers.
	maxSafeInt = 1<<53 - 1
)

// ErrMalformed is wrapped by every error Parse returns.
var ErrMalformed = errors.New("malformed receipt JSON")

// Parse reads one JSON document strictly, for canonicalisation: valid UTF-8
// only, no duplicate object member names, no number other than an integer
// of at most 2^53-1 in magnitude, no U+FFFD in a string (it is what a lone
// surrogate escape decodes to, so two different inputs could read alike),
// nothing after the value, and at most 32 levels of nesting. Objects become
// map[string]any, arrays []any, integers int64.
func Parse(data []byte) (any, error) {
	if len(data) > MaxDocument {
		return nil, fmt.Errorf("%w: larger than %d bytes", ErrMalformed, MaxDocument)
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("%w: not UTF-8", ErrMalformed)
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	v, err := parseValue(d, 0)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: data after the value", ErrMalformed)
	}
	return v, nil
}

func parseValue(d *json.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("%w: nested too deeply", ErrMalformed)
	}
	t, err := d.Token()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	switch t := t.(type) {
	case json.Delim:
		switch t {
		case '{':
			m := map[string]any{}
			for d.More() {
				k, err := d.Token()
				if err != nil {
					return nil, fmt.Errorf("%w: %w", ErrMalformed, err)
				}
				name, ok := k.(string)
				if !ok {
					return nil, fmt.Errorf("%w: object key", ErrMalformed)
				}
				if strings.ContainsRune(name, utf8.RuneError) {
					return nil, fmt.Errorf("%w: U+FFFD or a lone surrogate in a name", ErrMalformed)
				}
				if _, dup := m[name]; dup {
					return nil, fmt.Errorf("%w: duplicate member %q", ErrMalformed, name)
				}
				v, err := parseValue(d, depth+1)
				if err != nil {
					return nil, err
				}
				m[name] = v
			}
			if _, err := d.Token(); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrMalformed, err)
			}
			return m, nil
		case '[':
			list := []any{}
			for d.More() {
				v, err := parseValue(d, depth+1)
				if err != nil {
					return nil, err
				}
				list = append(list, v)
			}
			if _, err := d.Token(); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrMalformed, err)
			}
			return list, nil
		}
		return nil, fmt.Errorf("%w: unexpected %v", ErrMalformed, t)
	case string:
		if strings.ContainsRune(t, utf8.RuneError) {
			return nil, fmt.Errorf("%w: U+FFFD or a lone surrogate in a string", ErrMalformed)
		}
		return t, nil
	case json.Number:
		s := t.String()
		if !isInteger(s) {
			return nil, fmt.Errorf("%w: %s is not an integer", ErrMalformed, s)
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n > maxSafeInt || n < -maxSafeInt {
			return nil, fmt.Errorf("%w: %s is outside +-(2^53-1)", ErrMalformed, s)
		}
		return n, nil
	case bool, nil:
		return t, nil
	}
	return nil, fmt.Errorf("%w: unexpected token", ErrMalformed)
}

// isInteger reports whether s is a JSON integer in its shortest form: no
// fraction, no exponent, no leading zero, no "-0".
func isInteger(s string) bool {
	s, neg := strings.CutPrefix(s, "-")
	if s == "" || (s[0] == '0' && (len(s) > 1 || neg)) {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Canonical encodes a value Parse returned with the JSON Canonicalization
// Scheme (RFC 8785): object members sorted by the UTF-16 code units of their
// names, no whitespace, strings escaped as ECMAScript's JSON.stringify does,
// integers in decimal. Values of other types are an error.
func Canonical(v any) ([]byte, error) {
	var b bytes.Buffer
	if err := canonical(&b, v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func canonical(b *bytes.Buffer, v any) error {
	switch v := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(v))
	case int64:
		if v > maxSafeInt || v < -maxSafeInt {
			return errors.New("integer outside +-(2^53-1)")
		}
		b.WriteString(strconv.FormatInt(v, 10))
	case string:
		if !utf8.ValidString(v) || strings.ContainsRune(v, utf8.RuneError) {
			return errors.New("string is not valid UTF-8 or holds U+FFFD")
		}
		quote(b, v)
	case []any:
		b.WriteByte('[')
		for i, x := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := canonical(b, x); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, compareUTF16)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			if !utf8.ValidString(k) || strings.ContainsRune(k, utf8.RuneError) {
				return errors.New("member name is not valid UTF-8 or holds U+FFFD")
			}
			quote(b, k)
			b.WriteByte(':')
			if err := canonical(b, v[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("cannot canonicalise %T", v)
	}
	return nil
}

func compareUTF16(a, b string) int {
	return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b)))
}

func quote(b *bytes.Buffer, s string) {
	const hex = "0123456789abcdef"
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(`\u00`)
				b.WriteByte(hex[r>>4])
				b.WriteByte(hex[r&0xf])
				continue
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}

// CanonicalOf encodes v with encoding/json, then canonicalises the result,
// so a Go struct and the same document read back from a file give the same
// bytes.
func CanonicalOf(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	tree, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	return Canonical(tree)
}

// Text makes s safe to carry in a receipt: valid UTF-8 without U+FFFD,
// C0 or C1 control characters or bidirectional controls (which could make
// a verifier show "1001" for a different ID), at most n bytes.
func Text(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == utf8.RuneError, r < 0x20, r >= 0x7f && r <= 0x9f,
			r == 0x061c, r == 0x200e, r == 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
			return -1
		}
		return r
	}, s)
	if len(s) > n {
		s = s[:n]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}
