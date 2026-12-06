// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package exactjson reads JSON objects the way browsers and Chromium do:
// by exact key. encoding/json matches keys case-insensitively and keeps
// the last of repeated keys, so {"rpId":"a","RPID":"b"} reads as "b" in Go
// and "a" in a browser. Code that checks a message and then hands the same
// bytes to a browser reads it through this package, so both see the same
// values.
package exactjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

// ErrMalformed is JSON this package refuses: not one object, invalid
// UTF-8, or a key repeated in the same object.
var ErrMalformed = errors.New("malformed JSON object")

// Object reads one JSON object's members by exact key. It refuses invalid
// UTF-8 (encoding/json reads it as U+FFFD; other readers may not), a key
// that appears twice, and anything after the object.
func Object(b []byte) (Members, error) {
	if !utf8.Valid(b) {
		return nil, ErrMalformed
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, ErrMalformed
	}
	m := Members{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, ErrMalformed
		}
		k, ok := t.(string)
		if !ok {
			return nil, ErrMalformed
		}
		if _, dup := m[k]; dup {
			return nil, ErrMalformed
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, ErrMalformed
		}
		m[k] = v
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, ErrMalformed
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, ErrMalformed
	}
	return m, nil
}

// Members are an object's members by exact key.
type Members map[string]json.RawMessage

// Get returns the member named exactly name. It refuses an object that
// also has a key equal to name but for case (encoding/json would read that
// one as name too): such JSON is not one a browser wrote.
func (m Members) Get(name string) (json.RawMessage, bool, error) {
	for k := range m {
		if k != name && strings.EqualFold(k, name) {
			return nil, false, errors.New("JSON key " + k + " differs from " + name + " only by case")
		}
	}
	v, ok := m[name]
	if ok && string(v) == "null" {
		return nil, false, nil
	}
	return v, ok, nil
}

// String returns the string member named exactly name ("" when it is
// missing or null).
func (m Members) String(name string) (string, error) {
	v, ok, err := m.Get(name)
	if err != nil || !ok {
		return "", err
	}
	var s string
	if json.Unmarshal(v, &s) != nil {
		return "", errors.New("JSON member " + name + " is not a string")
	}
	return s, nil
}

// Bool returns the boolean member named exactly name (false when missing
// or null).
func (m Members) Bool(name string) (bool, error) {
	v, ok, err := m.Get(name)
	if err != nil || !ok {
		return false, err
	}
	var b bool
	if json.Unmarshal(v, &b) != nil {
		return false, errors.New("JSON member " + name + " is not a boolean")
	}
	return b, nil
}

// Object returns the object member named exactly name (nil when missing or
// null).
func (m Members) Object(name string) (Members, error) {
	v, ok, err := m.Get(name)
	if err != nil || !ok {
		return nil, err
	}
	o, err := Object(v)
	if err != nil {
		return nil, errors.New("JSON member " + name + " is not an object")
	}
	return o, nil
}
