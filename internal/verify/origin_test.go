// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"net/url"
	"testing"
)

// TestOriginSpellingsCompareEqual: --allow-origin and the page's origin are
// compared as strings, so every spelling of one origin must give one string
// (bug class 3). Before hostmatch, IDN and IP spellings did not.
func TestOriginSpellingsCompareEqual(t *testing.T) {
	for _, set := range [][]string{
		{"https://login.example.test", "HTTPS://LOGIN.Example.TEST.:443/", "https://login.example.test./"},
		{"https://xn--bcher-kva.example", "https://bücher.example", "https://BÜCHER.example:443"},
		{"http://127.0.0.1:8080", "http://0x7f.1:8080", "http://2130706433:8080", "http://[::ffff:127.0.0.1]:8080"},
	} {
		want, err := ParseOrigin(set[0])
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range set[1:] {
			u, err := url.Parse(s)
			if err != nil {
				t.Fatal(err)
			}
			if got := Origin(u); got != want {
				t.Errorf("Origin(%q) = %q, want %q", s, got, want)
			}
		}
	}
	for _, pair := range [][2]string{
		{"https://login.example.test", "https://login.example.test.evil.test"},
		{"https://login.example.test", "http://login.example.test"},
		{"https://login.example.test", "https://login.example.test:8443"},
	} {
		a, _ := url.Parse(pair[0])
		b, _ := url.Parse(pair[1])
		if Origin(a) == Origin(b) {
			t.Errorf("%q and %q compare equal", pair[0], pair[1])
		}
	}
}
