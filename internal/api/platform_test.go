// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"reflect"
	"testing"
)

func TestParseMetadataQuery(t *testing.T) {
	cases := map[string][]struct {
		path  []string
		value string
	}{
		"user_metadata['conformance']:'abc'":                 {{[]string{"conformance"}, `"abc"`}},
		`user_metadata["a"]["b"]:"x'y"`:                      {{[]string{"a", "b"}, `"x'y"`}},
		"user_metadata['n']:42 and user_metadata['ok']:true": {{[]string{"n"}, "42"}, {[]string{"ok"}, "true"}},
		`user_metadata['q']:'it\'s'`:                         {{[]string{"q"}, `"it's"`}},
	}
	for q, want := range cases {
		got, err := parseMetadataQuery(q)
		if err != nil || len(got) != len(want) {
			t.Fatalf("%s: %v %v", q, got, err)
		}
		for i := range want {
			if !reflect.DeepEqual(got[i].Path, want[i].path) || string(got[i].Value) != want[i].value {
				t.Errorf("%s clause %d: %v %s", q, i, got[i].Path, got[i].Value)
			}
		}
	}
	for _, q := range []string{"", "x", "user_metadata:'a'", "user_metadata['a']", "user_metadata['a']:", "user_metadata['a']:'b' OR user_metadata['c']:'d'",
		"user_metadata['a']:{}", "user_metadata['a']:[1]", "user_metadata['']:'a'", "user_metadata['a':'b'", "user_metadata['a']:'b' junk"} {
		if _, err := parseMetadataQuery(q); err == nil {
			t.Errorf("accepted %q", q)
		}
	}
}

func TestUniqueLabels(t *testing.T) {
	got, err := uniqueLabels([]string{"a", "b", "a"})
	if err != nil || !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := uniqueLabels([]string{" "}); err == nil {
		t.Fatal("accepted a blank label")
	}
}
