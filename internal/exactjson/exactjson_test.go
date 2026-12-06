// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package exactjson

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestObjectReadsExactKeys(t *testing.T) {
	m, err := Object([]byte(`{"a":"1","b":{"c":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if s, err := m.String("a"); err != nil || s != "1" {
		t.Fatalf("a = %q %v", s, err)
	}
	b, err := m.Object("b")
	if err != nil {
		t.Fatal(err)
	}
	if c, err := b.Bool("c"); err != nil || !c {
		t.Fatalf("c = %v %v", c, err)
	}
	if s, err := m.String("missing"); err != nil || s != "" {
		t.Fatalf("missing = %q %v", s, err)
	}
	for name, raw := range map[string]string{
		"repeated key":  `{"a":"1","a":"2"}`,
		"not an object": `["a"]`,
		"trailing data": `{"a":"1"}{}`,
		"invalid UTF-8": "{\"a\":\"\xff\"}",
		"unterminated":  `{"a":"1"`,
	} {
		if _, err := Object([]byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestGetRefusesWhatEncodingJSONWouldReadAsTheName is a differential test
// against encoding/json: it plants keys that encoding/json may read as a
// field of the given name (case, Unicode folds such as the long s and the
// Kelvin sign, delimiters) after the exact key, and checks that whenever
// encoding/json reads the planted one, Get refuses the object instead of
// reading a value a browser would not.
func TestGetRefusesWhatEncodingJSONWouldReadAsTheName(t *testing.T) {
	variants := []string{"rpid", "RPID", "rpID", "RpId", "rp_id", "rp-id", "rpId ", "r\\u0070Id", "\\u0072pid",
		"\\u017Fhallenge", "CHALLENGE", "chaLLenge", "\\u212Aey", "KEY", "s\\u212Aey", "\\u017FKEY", "skey"}
	taken := 0
	for _, name := range []string{"rpId", "challenge", "sKey", "key"} {
		typ := reflect.StructOf([]reflect.StructField{{Name: "F", Type: reflect.TypeFor[string](), Tag: reflect.StructTag(`json:"` + name + `"`)}})
		for _, v := range variants {
			raw := []byte(`{"` + name + `":"exact","` + v + `":"other"}`)
			p := reflect.New(typ)
			if err := json.Unmarshal(raw, p.Interface()); err != nil {
				t.Fatal(err)
			}
			goRead := p.Elem().Field(0).String()
			m, err := Object(raw)
			if err != nil {
				continue // refused outright: an escape spelled the exact key again
			}
			s, err := m.String(name)
			if goRead != "exact" {
				taken++
				if err == nil {
					t.Errorf("%s: encoding/json reads %q, Get read %q without refusing", raw, goRead, s)
				}
			}
			if err == nil && s != "exact" {
				t.Errorf("%s: Get read %q", raw, s)
			}
		}
	}
	if taken == 0 {
		t.Fatal("no planted key was read by encoding/json: the test plants nothing")
	}
}
