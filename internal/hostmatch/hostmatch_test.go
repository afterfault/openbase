// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package hostmatch

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/net/idna"
)

func TestCanonical(t *testing.T) {
	for in, want := range map[string]string{
		"Example.COM":           "example.com",
		"example.com.":          "example.com",
		"bücher.example":        "xn--bcher-kva.example",
		"XN--BCHER-KVA.example": "xn--bcher-kva.example",
		"ｅｘａｍｐｌｅ．ｃｏｍ":           "example.com",
		"example。com":           "example.com",
		"2130706433":            "127.0.0.1",
		"0x7f.1":                "127.0.0.1",
		"0177.0.0.1":            "127.0.0.1",
		"[::ffff:127.0.0.1]":    "127.0.0.1",
		"[2001:DB8::1]":         "2001:db8::1",
		"::1":                   "::1",
		"a_b.example.com":       "a_b.example.com",
		// UTS #46 drops a BOM the way the browser's URL parser does, so the
		// policy sees the host the browser opens.
		"\uFEFFexample.com": "example.com",
	} {
		got, err := Canonical(in)
		if err != nil || got != want {
			t.Errorf("Canonical(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", ".", "example.com:443", "exa mple.com", "example.com\r\n", "example.com\n", "exam\u200Dple.com",
		"a@b.com", "a/b", "a\\b.com", "[::1", "fe80::1%eth0", "%65xample.com", "256.0.0.1", "1.2.3.4.5", "a..b", strings.Repeat("a", 64) + ".com"} {
		if got, err := Canonical(in); err == nil {
			t.Errorf("Canonical(%q) = %q, want an error", in, got)
		}
	}
}

func TestPublicSuffixWildcardsAreRefused(t *testing.T) {
	for _, o := range []Options{{}, {BareCoversSubdomains: true}} {
		for _, e := range []string{"*.co.uk", "*.com", "*.github.io", "*.CO.UK.", "*.xn--p1ai", "*.localhost", "*.test", "*.s3.amazonaws.com"} {
			if _, err := Compile([]string{e}, o); err == nil || !errors.Is(err, ErrPublicSuffix) {
				t.Errorf("%+v: Compile(%q) = %v, want a public-suffix error", o, e, err)
			}
		}
	}
	for _, e := range []string{"com", "co.uk", "github.io"} {
		if _, err := Compile([]string{e}, Options{BareCoversSubdomains: true}); !errors.Is(err, ErrPublicSuffix) {
			t.Errorf("bare %q covering subdomains: %v", e, err)
		}
		// As one exact host it covers one host only.
		if _, err := Compile([]string{e}, Options{}); err != nil {
			t.Errorf("exact %q: %v", e, err)
		}
	}
	for _, e := range []string{"*.example.co.uk", "*.user.github.io", "localhost", "*.example.com"} {
		if _, err := Compile([]string{e}, Options{BareCoversSubdomains: true}); err != nil {
			t.Errorf("Compile(%q) = %v", e, err)
		}
	}
	// A block list may be broad.
	if _, err := Compile([]string{"*.co.uk", "com"}, Options{BareCoversSubdomains: true, AllowPublicSuffix: true}); err != nil {
		t.Errorf("block list: %v", err)
	}
}

func TestBadEntries(t *testing.T) {
	for _, e := range []string{"", " ", "*", "*.", "*.*.x.com", "**.x.com", "x.com/", "x.com:443", "*.127.0.0.1", "*.[::1]", "user@x.com", "https://x.com", "x.com?", "x.com#", "*x.com"} {
		if _, err := Compile([]string{e}, Options{}); err == nil {
			t.Errorf("Compile(%q) accepted", e)
		}
	}
}

func TestEmptyAndNilListsMatchNothing(t *testing.T) {
	var nilList *List
	empty, err := Compile(nil, Options{BareCoversSubdomains: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []*List{nilList, empty} {
		for _, h := range []string{"example.com", "", "127.0.0.1", "localhost"} {
			if l.Match(h) || l.MatchURL("https://"+h+"/") {
				t.Errorf("an empty list matched %q", h)
			}
		}
		if !l.Empty() {
			t.Error("Empty")
		}
	}
}

func TestMatch(t *testing.T) {
	exact := MustCompile([]string{"example.com", "*.sub.example.org", "10.0.0.1", "[::1]"}, Options{})
	tree := MustCompile([]string{"example.com", "*.sub.example.org", "10.0.0.1", "[::1]"}, Options{BareCoversSubdomains: true})
	cases := []struct {
		host        string
		exact, tree bool
	}{
		{"example.com", true, true},
		{"EXAMPLE.com.", true, true},
		{"a.example.com", false, true},
		{"a.b.EXAMPLE.COM.", false, true},
		{"evilexample.com", false, false},
		{"example.com.evil.com", false, false},
		{"example.co", false, false},
		{"sub.example.org", false, false},
		{"x.sub.example.org", true, true},
		{"xsub.example.org", false, false},
		{"10.0.0.1", true, true},
		{"0x0a.0.0.1", true, true},
		{"167772161", true, true},
		{"x.10.0.0.1", false, false},
		{"::1", true, true},
		{"[::1]", true, true},
		{"::2", false, false},
		{"example.com:443", false, false},
		{"example.com\r\n", false, false},
		{"\uFEFFexample.com", true, true},
		{"\uFEFFevil.com", false, false},
		{"", false, false},
	}
	for _, c := range cases {
		if got := exact.Match(c.host); got != c.exact {
			t.Errorf("exact.Match(%q) = %v", c.host, got)
		}
		if got := tree.Match(c.host); got != c.tree {
			t.Errorf("tree.Match(%q) = %v", c.host, got)
		}
	}
	idn := MustCompile([]string{"*.bücher.example"}, Options{})
	if !idn.Match("shop.xn--bcher-kva.example") || !idn.Match("SHOP.BÜCHER.example.") || idn.Match("xn--bcher-kva.example") {
		t.Error("IDN wildcard")
	}
	for raw, want := range map[string]bool{
		"https://a.example.com/x":                 true,
		"https://example.com@evil.com/":           false,
		"https://evil.com/?https://a.example.com": false,
		"https://a.example.com:8443/":             true,
		"https://a.example.com./":                 true,
		"//a.example.com/":                        true,
		"https://evil.com\\@a.example.com/":       false,
		"mailto:a.example.com":                    false,
		"https://[::1]:8080/":                     true,
	} {
		if got := tree.MatchURL(raw); got != want {
			t.Errorf("MatchURL(%q) = %v", raw, got)
		}
	}
}

func TestUnder(t *testing.T) {
	for _, c := range []struct {
		host, domain string
		want         bool
	}{
		{"a.example.com", "example.com", true},
		{"example.com", "EXAMPLE.COM.", true},
		{"aexample.com", "example.com", false},
		{"example.com", "a.example.com", false},
		{"127.0.0.1", "0.0.1", false},
		{"1.2.3.4", "1.2.3.4", true},
		{"a.localhost", "localhost", true},
		{"localhost.evil", "localhost", false},
		{"x", "", false},
	} {
		if got := Under(c.host, c.domain); got != c.want {
			t.Errorf("Under(%q, %q) = %v", c.host, c.domain, got)
		}
	}
}

func TestOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"HTTPS://Login.Example.COM.:443/x": "https://login.example.com",
		"http://example.com:80":            "http://example.com",
		"http://example.com:8080":          "http://example.com:8080",
		"https://bücher.example/":          "https://xn--bcher-kva.example",
		"https://[::FFFF:127.0.0.1]/":      "https://127.0.0.1",
		"https://[2001:db8::1]:8443":       "https://[2001:db8::1]:8443",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := Origin(u); got != want {
			t.Errorf("Origin(%q) = %q, want %q", raw, got, want)
		}
	}
}

// reference is a slow, plain reading of "is the URL's host example.com or
// under it", built on net/url and the idna package's own lookup profile,
// sharing no code with Canonical.
func reference(raw string) (match, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" {
		return false, true
	}
	h := u.Hostname()
	if strings.ContainsAny(h, ":%") {
		return false, false
	}
	ascii, err := idna.Lookup.ToASCII(strings.TrimSuffix(h, "."))
	if err != nil {
		return false, false // the reference refuses what Canonical may accept (underscores)
	}
	ascii = strings.TrimSuffix(strings.ToLower(ascii), ".")
	labels := strings.Split(ascii, ".")
	if last := labels[len(labels)-1]; last != "" && strings.Trim(last, "0123456789") == "" || strings.HasPrefix(last, "0x") {
		return false, false // WHATWG IPv4 forms: compared in TestMatch instead
	}
	want := []string{"example", "com"}
	if len(labels) < len(want) {
		return false, true
	}
	for i := range want {
		if labels[len(labels)-len(want)+i] != want[i] {
			return false, true
		}
	}
	for _, l := range labels {
		if l == "" {
			return false, false
		}
	}
	return true, true
}

var fuzzSeeds = []string{
	"https://example.com/", "https://api.example.com/x", "https://EXAMPLE.com", "https://example.com./",
	"https://example.com.evil.net/", "https://evil.net/?https://example.com", "https://example.com@evil.net/",
	"https://notexample.com/", "https://example.com:8443/", "https://[::1]/", "//example.com/",
	"https://xn--exmple-cua.com/", "https://exämple.com/", "https://ｅｘａｍｐｌｅ.com/", "https://example。com/",
	"https://a.example.com\r\n/", "https://\uFEFFexample.com/", "https://example.com%2e/", "https://example..com/",
	"https://a_b.example.com/", "https://example.co.uk/", "https://0x7f.1/",
}

// FuzzMatchURL checks the list against the reference: whenever both accept
// the input, they must agree; and the list never matches a URL whose host
// the reference cannot read as under example.com.
func FuzzMatchURL(f *testing.F) {
	for _, s := range fuzzSeeds {
		f.Add(s)
	}
	l := MustCompile([]string{"example.com"}, Options{BareCoversSubdomains: true})
	f.Fuzz(func(t *testing.T, raw string) {
		got := l.MatchURL(raw)
		want, ok := reference(raw)
		if ok && got != want {
			t.Fatalf("MatchURL(%q) = %v, reference says %v", raw, got, want)
		}
		if got && !ok {
			u, _ := url.Parse(raw)
			h, _ := Canonical(u.Hostname())
			if !strings.HasSuffix("."+h, ".example.com") {
				t.Fatalf("MatchURL(%q) matched host %q", raw, h)
			}
		}
	})
}

// FuzzCanonical checks that Canonical is idempotent, that its output is
// what net/url reads back as the host of a URL built from it, and that the
// idna package agrees the output is already in lookup form.
func FuzzCanonical(f *testing.F) {
	for _, s := range []string{"Example.COM.", "bücher.example", "0x7f.1", "[::ffff:1.2.3.4]", "a_b.c", "ｅｘａｍｐｌｅ．ｃｏｍ", "xn--bcher-kva.example", "1.2.3", "example.com\r"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		h, err := Canonical(raw)
		if err != nil {
			return
		}
		again, err := Canonical(h)
		if err != nil || again != h {
			t.Fatalf("Canonical(%q) = %q, then %q, %v", raw, h, again, err)
		}
		host := h
		if strings.Contains(h, ":") {
			host = "[" + h + "]"
		}
		u, err := url.Parse("https://" + host + "/")
		if err != nil || u.Hostname() != h {
			t.Fatalf("Canonical(%q) = %q, which net/url reads as %q (%v)", raw, h, u.Hostname(), err)
		}
		if !IsIP(h) && !strings.Contains(h, "_") {
			if ascii, err := idna.Lookup.ToASCII(h); err == nil && ascii != h {
				t.Fatalf("Canonical(%q) = %q, but idna maps it to %q", raw, h, ascii)
			}
		}
	})
}
