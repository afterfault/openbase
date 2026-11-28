// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package botauth

import (
	"strings"
	"testing"
)

// A signature covers the authority but not the scheme, so one sent over
// plain http could be copied and replayed over https within its lifetime.
// Only https (and wss) requests are signed, and no Fetch pattern pauses
// plain http.
func TestScopeSignsOnlyTLS(t *testing.T) {
	hosts, err := NewScope(false, []string{"shop.example", "*.api.example", "10.0.0.7"})
	if err != nil {
		t.Fatal(err)
	}
	all, err := NewScope(true, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*Scope{hosts, all} {
		for raw, want := range map[string]bool{
			"https://shop.example/":       true,
			"wss://shop.example/socket":   true,
			"https://v1.api.example/":     true,
			"https://10.0.0.7:8443/":      true,
			"http://shop.example/":        false,
			"http://SHOP.example:8080/a":  false,
			"http://v1.api.example/":      false,
			"http://10.0.0.7/":            false,
			"ws://shop.example/socket":    false,
			"http://shop.example:443/":    false,
			"HTTP://shop.example/":        false,
			"https://shop.example:80/a?b": true,
		} {
			if got := s.Match(raw); got != want {
				t.Errorf("all=%v: Match(%q) = %v, want %v", s.All(), raw, got, want)
			}
		}
		for _, p := range s.Patterns() {
			if !strings.HasPrefix(p, "https://") {
				t.Errorf("all=%v: pattern %q pauses more than https", s.All(), p)
			}
		}
	}
}

// A wildcard at or above a public suffix (the PSL's ICANN and private
// sections) would sign for unrelated sites; only scope "all" is that broad.
func TestScopeRefusesPublicSuffixWildcards(t *testing.T) {
	for _, h := range []string{"*.com", "*.COM", "*.github.io", "*.co.uk", "*.localhost", "*.io", "*.blogspot.com", "*.com."} {
		_, err := NewScope(false, []string{"shop.example", h})
		if err == nil {
			t.Errorf("%s accepted", h)
			continue
		}
		if !strings.Contains(err.Error(), "public suffix") || !strings.Contains(err.Error(), "\"all\"") {
			t.Errorf("%s: unhelpful error %q", h, err)
		}
	}
	// One label below a public suffix is a registrable domain: fine.
	for _, h := range []string{"*.example.com", "*.shop.github.io", "*.example.co.uk", "com", "github.io"} {
		if _, err := NewScope(false, []string{h}); err != nil {
			t.Errorf("%s refused: %v", h, err)
		}
	}
}
