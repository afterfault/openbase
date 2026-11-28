// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package botauth

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

func TestScopeMatch(t *testing.T) {
	s, err := NewScope(false, []string{"Shop.Example", "*.api.example", "10.0.0.7", "[2001:db8::1]", "xn--bcher-kva.example", "shop.example"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.Hosts(), ","); got != "shop.example,*.api.example,10.0.0.7,2001:db8::1,xn--bcher-kva.example" {
		t.Fatalf("hosts %s", got)
	}
	for raw, want := range map[string]bool{
		"https://shop.example/":              true,
		"https://SHOP.example:8080/a?b":      true,
		"https://shop.example./":             true,
		"https://www.shop.example/":          false, // exact entries do not cover subdomains
		"https://api.example/":               false, // a wildcard does not cover its parent
		"https://v1.api.example/":            true,
		"https://a.b.api.example/x":          true,
		"https://evilapi.example/":           false,
		"https://api.example.evil/":          false,
		"https://10.0.0.7/":                  true,
		"https://0x0a.0.0.7/":                true, // the same IPv4 address spelled in hex
		"https://10.0.0.8/":                  false,
		"https://[2001:db8::1]:443/":         true,
		"https://bücher.example/":            true,
		"wss://shop.example/":                true,
		"http://shop.example/":               false,
		"ftp://shop.example/":                false,
		"data:text/html,shop.example":        false,
		"https://user@shop.example/":         false,
		"https://evil.example/?shop.example": false,
		"not a url":                          false,
		"":                                   false,
	} {
		if got := s.Match(raw); got != want {
			t.Errorf("Match(%q) = %v, want %v", raw, got, want)
		}
	}
	all, _ := NewScope(true, nil)
	if !all.Match("https://anything.example/") || !all.Match("https://10.1.1.1/") || all.Match("http://10.1.1.1/") || all.Match("file:///etc/passwd") || all.Match("chrome://settings") {
		t.Error("scope all")
	}
	var none *Scope
	if none.Match("https://shop.example/") || !none.Empty() || none.Patterns() != nil {
		t.Error("nil scope signs")
	}
	empty, _ := NewScope(false, nil)
	if !empty.Empty() || empty.Match("https://shop.example/") {
		t.Error("empty scope signs")
	}
}

func TestScopeRejects(t *testing.T) {
	for _, bad := range [][]string{{"*.10.0.0.1"}, {"exa mple.com"}, {"example.com/path"}, {"https://example.com"}, {"*"}, {"*.*.example.com"}, {"ex*ample.com"}, {""}, {"example.com:8080"}, {"user@example.com"}} {
		if _, err := NewScope(false, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := NewScope(true, []string{"example.com"}); err == nil {
		t.Error("all with hosts accepted")
	}
	many := make([]string, MaxScopeHosts+1)
	for i := range many {
		many[i] = fmt.Sprintf("h%d.example", i)
	}
	if _, err := NewScope(false, many); err == nil {
		t.Error("too many hosts accepted")
	}
}

// globMatch is CDP's Fetch urlPattern matching: '*' is any run of
// characters, '?' exactly one, backslash escapes. The reference the patterns
// are checked against.
func globMatch(p, s string) bool {
	if p == "" {
		return s == ""
	}
	switch p[0] {
	case '*':
		for i := 0; i <= len(s); i++ {
			if globMatch(p[1:], s[i:]) {
				return true
			}
		}
		return false
	case '?':
		return s != "" && globMatch(p[1:], s[1:])
	case '\\':
		if len(p) > 1 {
			p = p[1:]
		}
	}
	return s != "" && s[0] == p[0] && globMatch(p[1:], s[1:])
}

// Every URL Match signs must be paused by one of the Fetch patterns, or it
// would leave unsigned. Random hosts around the scope's entries.
func TestScopePatternsCoverMatches(t *testing.T) {
	entries := []string{"shop.example", "*.api.example", "10.0.0.7", "2001:db8::1"}
	s, err := NewScope(false, entries)
	if err != nil {
		t.Fatal(err)
	}
	pats := s.Patterns()
	r := rand.New(rand.NewPCG(1, 2))
	labels := []string{"shop", "api", "v1", "www", "example", "evil", "a-b", "x"}
	hosts := []string{"shop.example", "v1.api.example", "a.b.api.example", "10.0.0.7", "[2001:db8::1]", "api.example", "evil.example"}
	for range 3000 {
		var h string
		if r.IntN(2) == 0 {
			h = hosts[r.IntN(len(hosts))]
		} else {
			n := 1 + r.IntN(4)
			parts := make([]string, n)
			for i := range parts {
				parts[i] = labels[r.IntN(len(labels))]
			}
			h = strings.Join(parts, ".")
		}
		raw := []string{"http://", "https://"}[r.IntN(2)] + h
		if r.IntN(3) == 0 {
			raw += fmt.Sprintf(":%d", 1+r.IntN(65535))
		}
		raw += []string{"/", "/a?b=c", "/x/y#z", "/?q=shop.example"}[r.IntN(4)]
		if !s.Match(raw) {
			continue
		}
		covered := false
		for _, p := range pats {
			if globMatch(p, raw) {
				covered = true
				break
			}
		}
		if !covered {
			t.Fatalf("%s is signed but no Fetch pattern pauses it (%v)", raw, pats)
		}
	}
	all, _ := NewScope(true, nil)
	for _, raw := range []string{"https://a.example/", "https://10.0.0.1:8443/x"} {
		if !globMatch(all.Patterns()[0], raw) {
			t.Fatalf("scope all does not pause %s", raw)
		}
	}
	// With insecure http allowed, the http IP-literal requests it signs
	// are paused too.
	s.AllowInsecureHTTP()
	all.AllowInsecureHTTP()
	pats = append(s.Patterns(), all.Patterns()...)
	for _, raw := range []string{"http://10.0.0.7/", "http://10.0.0.7:8080/a", "http://[2001:db8::1]:80/", "http://10.9.9.9/"} {
		covered := false
		for _, p := range pats {
			covered = covered || globMatch(p, raw)
		}
		if !covered {
			t.Fatalf("%s is signed but no Fetch pattern pauses it (%v)", raw, pats)
		}
	}
}

// OPENBASE_BOTAUTH_INSECURE_HTTP signs plain http for test sites, and only
// to IP literals: never a name someone could also serve over https.
func TestScopeInsecureHTTP(t *testing.T) {
	s, err := NewScope(false, []string{"shop.example", "*.api.example", "10.0.0.7"})
	if err != nil {
		t.Fatal(err)
	}
	s.AllowInsecureHTTP()
	all, _ := NewScope(true, nil)
	all.AllowInsecureHTTP()
	for raw, want := range map[string]bool{
		"http://10.0.0.7:8080/":  true,
		"http://10.0.0.8/":       false,
		"http://shop.example/":   false,
		"http://v1.api.example/": false,
		"https://shop.example/":  true,
		"https://10.0.0.7/":      true,
	} {
		if got := s.Match(raw); got != want {
			t.Errorf("Match(%q) = %v, want %v", raw, got, want)
		}
	}
	if !all.Match("http://10.1.1.1/") || all.Match("http://a.example/") {
		t.Error("insecure scope all")
	}
	if got := strings.Join(s.Patterns(), " "); got != "https://shop.example* https://*.api.example* https://10.0.0.7* http://10.0.0.7*" {
		t.Errorf("patterns %s", got)
	}
	var none *Scope
	none.AllowInsecureHTTP()
}

func ascii(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func FuzzScopeMatch(f *testing.F) {
	for _, s := range []string{"https://shop.example/", "https://v1.api.example/", "http://[::1]/", "https://evil.example/?x", "https://SHOP.EXAMPLE.:1/", "http://0.api.example", "https://0.api.example"} {
		f.Add(s)
	}
	s, err := NewScope(false, []string{"shop.example", "*.api.example"})
	if err != nil {
		f.Fatal(err)
	}
	pats := s.Patterns()
	f.Fuzz(func(t *testing.T, raw string) {
		if !s.Match(raw) {
			return
		}
		for _, p := range pats {
			if globMatch(p, strings.ToLower(raw)) || globMatch(p, raw) {
				return
			}
		}
		// Chromium canonicalises URLs before Fetch sees them; only
		// canonical spellings must be covered.
		if raw == strings.ToLower(raw) && !strings.ContainsAny(raw, "\\%") && strings.Count(raw, "://") == 1 && ascii(raw) {
			t.Fatalf("%q signed but not paused", raw)
		}
	})
}
