// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package navpolicy

import (
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

func TestHost(t *testing.T) {
	for in, want := range map[string]string{
		"Example.COM.":           "example.com",
		"example.com":            "example.com",
		"münchen.de":             "xn--mnchen-3ya.de",
		"MÜNCHEN.de":             "xn--mnchen-3ya.de",
		"xn--mnchen-3ya.de":      "xn--mnchen-3ya.de",
		"ｅｘａｍｐｌｅ．ｃｏｍ":            "example.com",
		"example。com":            "example.com",
		"r3---sn-abc.example":    "r3---sn-abc.example",
		"_dmarc.example.com":     "_dmarc.example.com",
		"1.2.3.0x1g":             "1.2.3.0x1g",
		"127.0.0.1":              "127.0.0.1",
		"2130706433":             "127.0.0.1",
		"0x7f000001":             "127.0.0.1",
		"0x7F.1":                 "127.0.0.1",
		"0177.0.0.1":             "127.0.0.1",
		"017700000001":           "127.0.0.1",
		"127.1":                  "127.0.0.1",
		"10.0.258":               "10.0.1.2",
		"169.254.169.254.":       "169.254.169.254",
		"１２７.０.０.１":              "127.0.0.1",
		"0x":                     "0.0.0.0",
		"[::1]":                  "::1",
		"::1":                    "::1",
		"[::ffff:127.0.0.1]":     "127.0.0.1",
		"[::ffff:7f00:1]":        "127.0.0.1",
		"[0:0:0:0:0:ffff:a00:1]": "10.0.0.1",
		"[2001:DB8::1]":          "2001:db8::1",
	} {
		got, err := Host(in)
		if err != nil || got != want {
			t.Errorf("Host(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", ".", "a..b", "[::1", "[fe80::1%25eth0]", "fe80::1%eth0", "256.0.0.1", "1.2.3.4.5", "0x100.0.0.1",
		"4294967296", "1.256.1", "09.0.0.1", "exa mple.com", "example.com:80", "a/b", "a@b", "[127.0.0.1]", "ex%61mple.com",
		strings.Repeat("a", 64) + ".com", strings.Repeat("a.", 127) + "com", "a\\b", "\u0000x"} {
		if got, err := Host(in); err == nil {
			t.Errorf("Host(%q) = %q, want an error", in, got)
		}
	}
}

func TestParseURL(t *testing.T) {
	for in, want := range map[string]string{
		"HTTPS://Example.COM./a/%7euser/%2e%2e/b?q=%7e%2f": "https://example.com/a/b",
		"http://example.com:80":                            "http://example.com/",
		"http://example.com:8080/x/./y/":                   "http://example.com:8080/x/y/",
		"wss://[::ffff:127.0.0.1]:443/socket":              "wss://127.0.0.1/socket",
		"http://2130706433/":                               "http://127.0.0.1/",
		"https://[2001:db8::1]:8443/":                      "https://[2001:db8::1]:8443/",
		"https://example.com/%41%2F%2f":                    "https://example.com/A%2F%2F",
	} {
		u, err := ParseURL(in)
		if err != nil || u.String() != want {
			t.Errorf("ParseURL(%q) = %q, %v; want %q", in, u.String(), err, want)
		}
	}
	if u, _ := ParseURL("https://example.com/a?b=%7e%2f"); u.Query != "b=~%2F" {
		t.Errorf("query %q", u.Query)
	}
	for _, in := range []string{"https://example.com:0/", "https://example.com:65536/", "https://example.com:+1/", "file:///etc/passwd", "data:text/html,x",
		"https://[fe80::1%25eth0]/", "https://exa%20mple.com/", "javascript:alert(1)", "https://256.256.256.256/"} {
		if u, err := ParseURL(in); err == nil {
			t.Errorf("ParseURL(%q) = %+v, want an error", in, u)
		}
	}
}

func TestDomainRules(t *testing.T) {
	p := mustCompile(t, contract.NavigationRules{AllowedDomains: []string{"example.com", "*.example.org", "münchen.de", "203.0.113.7"}, BlockedDomains: []string{"admin.example.com", "[2001:db8::1]"}})
	for host, ok := range map[string]bool{
		"example.com": true, "www.example.com": true, "a.b.example.com": true, "admin.example.com": false, "x.admin.example.com": false,
		"example.org": false, "www.example.org": true, "badexample.com": false, "example.com.evil.net": false,
		"xn--mnchen-3ya.de": true, "203.0.113.7": true, "203.0.113.8": false, "2001:db8::1": false, "7.203.0.113.7": false,
	} {
		if got := p.Host(host).Allowed(); got != ok {
			t.Errorf("Host(%q) allowed=%v, want %v", host, got, ok)
		}
	}
	if d := p.Host("admin.example.com"); d.Kind != contract.ViolationDomain || d.Rule != "admin.example.com" {
		t.Errorf("decision %+v", d)
	}
	if d := p.Host("other.net"); d.Rule != "allowedDomains" {
		t.Errorf("decision %+v", d)
	}
	for _, raw := range []string{"https://EXAMPLE.com./", "https://ex%61mple.com/", "https://0x7f.1/", "https://ｅｘａｍｐｌｅ.com/"} {
		block := mustCompile(t, contract.NavigationRules{BlockedDomains: []string{"example.com", "127.0.0.1"}})
		if d := block.Check(raw); d.Allowed() && !strings.Contains(raw, "%61") {
			t.Errorf("Check(%q) allowed", raw)
		}
	}
}

func TestURLPatterns(t *testing.T) {
	p := mustCompile(t, contract.NavigationRules{BlockedURLs: []string{"https://example.com/admin/*", "*://*.example.net/*.zip", "https://example.com/login", "https://example.com/search?q=*secret*", "*://tracker.example"}})
	for raw, ok := range map[string]bool{
		"https://example.com/":                     true,
		"https://example.com/admin/":               false,
		"https://example.com/admin/users?id=1":     false,
		"https://example.com/%61dmin/x":            false,
		"https://example.com/x/../admin/x":         false,
		"https://example.com/x/%2e%2e/admin/x":     false,
		"https://EXAMPLE.com:443/admin/x":          false,
		"https://example.com/Admin/x":              true,
		"http://example.com/admin/x":               true,
		"https://example.com/login":                false,
		"https://example.com/login?next=/":         false,
		"https://example.com/login/":               true,
		"https://cdn.example.net/files/a.zip":      false,
		"ws://cdn.example.net/a.zip":               false,
		"https://example.net/a.zip":                true,
		"https://example.com/search?q=my-secret-1": false,
		"https://example.com/search?q=public":      true,
		"wss://tracker.example/ws":                 false,
		"http://tracker.example:8080/":             false,
		"data:text/html,hi":                        true,
		"about:blank":                              true,
		"https://exa%20mple.com/":                  false,
	} {
		if got := p.Check(raw).Allowed(); got != ok {
			t.Errorf("Check(%q) allowed=%v, want %v", raw, got, ok)
		}
	}
	if p.Host("example.com") != (Decision{}) || p.Host("tracker.example").Allowed() {
		t.Error("only a whole-host pattern applies to a bare host")
	}
	allow := mustCompile(t, contract.NavigationRules{AllowedURLs: []string{"*://docs.example.com/guide/*", "*://*.cdn.example/*"}})
	for raw, ok := range map[string]bool{
		"https://docs.example.com/guide/a": true, "https://docs.example.com/other": false, "http://docs.example.com/guide/a": true,
		"https://a.cdn.example/x.js": true, "https://cdn.example/x.js": false, "https://evil.example/": false,
	} {
		if got := allow.Check(raw).Allowed(); got != ok {
			t.Errorf("allow Check(%q) = %v, want %v", raw, got, ok)
		}
	}
	if !allow.Host("docs.example.com").Allowed() || allow.Host("evil.example").Allowed() {
		t.Error("allowedUrls must admit only their hosts at the tunnel")
	}
	if !p.URLRules() || mustCompile(t, contract.NavigationRules{BlockedDomains: []string{"a.com"}}).URLRules() {
		t.Error("URLRules")
	}
}

func TestLayersOnlyNarrow(t *testing.T) {
	project := &contract.NavigationRules{AllowedDomains: []string{"example.com"}, Downloads: "block", MaxDownloadBytes: 100}
	session := &contract.NavigationRules{AllowedDomains: []string{"example.com", "other.com"}, BlockedDomains: []string{"admin.example.com"}, Downloads: "allow", MaxDownloadBytes: 1000}
	eff := Effective(project, session)
	p, err := Compile(eff)
	if err != nil {
		t.Fatal(err)
	}
	for host, ok := range map[string]bool{"example.com": true, "other.com": false, "admin.example.com": false} {
		if got := p.Host(host).Allowed(); got != ok {
			t.Errorf("%s allowed=%v, want %v", host, got, ok)
		}
	}
	if !eff.BlockDownloads() || eff.MaxDownloadBytes() != 100 {
		t.Errorf("downloads widened: block=%v max=%d", eff.BlockDownloads(), eff.MaxDownloadBytes())
	}
	if Effective(nil, &contract.NavigationRules{}) != nil || Effective(nil, nil) != nil {
		t.Error("an empty policy should be nil")
	}
	var none *Policy
	if !none.Check("http://anything/").Allowed() || none.URLRules() {
		t.Error("nil policy")
	}
	if (*contract.NavigationPolicy)(nil).BlockDownloads() || (*contract.NavigationPolicy)(nil).MaxDownloadBytes() != 0 {
		t.Error("nil contract policy")
	}
}

func TestDecode(t *testing.T) {
	r, err := Decode([]byte(` {"allowedDomains":["Example.com","example.com","*.München.de"],"blockedUrls":["HTTPS://Example.com/a"],"downloads":"block","maxDownloadBytes":5} `))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.AllowedDomains, ",") != "example.com,*.xn--mnchen-3ya.de" || r.BlockedURLs[0] != "HTTPS://Example.com/a" || r.Downloads != "block" {
		t.Fatalf("%+v", r)
	}
	for raw, want := range map[string]string{
		`[]`:                                       "JSON object",
		`{"allowedDomain":["a.com"]}`:              "unknown field",
		`{"allowedDomains":"a.com"}`:               "wrong type",
		`{"allowedDomains":["a.com/x"]}`:           "allowedDomains entry",
		`{"allowedDomains":["*"]}`:                 "allowedDomains entry",
		`{"blockedDomains":["*.1.2.3.4"]}`:         "blockedDomains entry",
		`{"blockedUrls":["example.com/x"]}`:        "scheme",
		`{"blockedUrls":["ftp://example.com/"]}`:   "scheme",
		`{"blockedUrls":["https://a b/"]}`:         "space",
		`{"blockedUrls":["https://a.com/#x"]}`:     "fragment",
		`{"blockedUrls":["https://*a.com/"]}`:      "invalid host",
		`{"blockedUrls":["https://a.com:99999/"]}`: "invalid port",
		`{"allowedUrls":["https://[::1/"]}`:        "IPv6",
		`{"downloads":"maybe"}`:                    "downloads",
		`{"maxDownloadBytes":-1}`:                  "maxDownloadBytes",
		`{} {}`:                                    "single",
		`{"allowedDomains":[1]}`:                   "wrong type",
	} {
		if _, err := Decode([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Decode(%s) = %v, want %q", raw, err, want)
		}
	}
	many := make([]string, MaxEntries+1)
	for i := range many {
		many[i] = "a.com"
	}
	if _, err := Validate(contract.NavigationRules{BlockedDomains: many}); err == nil {
		t.Error("accepted too many entries")
	}
	if _, err := Validate(contract.NavigationRules{BlockedURLs: []string{"https://a.com/" + strings.Repeat("x", 2048)}}); err == nil {
		t.Error("accepted a long pattern")
	}
	if _, err := Compile(&contract.NavigationPolicy{Layers: []contract.NavigationRules{{Downloads: "x"}}}); err == nil {
		t.Error("compiled an invalid layer")
	}
}

// TestGlobReference compares glob with a regular-expression reference on
// random patterns and inputs over a small alphabet, where overlaps are common.
func TestGlobReference(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	word := func(alpha string, n int) string {
		b := make([]byte, rng.IntN(n+1))
		for i := range b {
			b[i] = alpha[rng.IntN(len(alpha))]
		}
		return string(b)
	}
	for range 50000 {
		pat, s := word("ab*", 8), word("ab", 10)
		ref := regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(pat), `\*`, ".*") + "$").MatchString(s)
		if got := glob(pat, s); got != ref {
			t.Fatalf("glob(%q, %q) = %v, reference %v", pat, s, got, ref)
		}
	}
}

// TestIPv4Reference checks the WHATWG IPv4 parser against strconv on random
// single numbers and dotted forms.
func TestIPv4Reference(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for range 20000 {
		v := rng.Uint32()
		a, b, c, d := v>>24, v>>16&255, v>>8&255, v&255
		want := strings.Join([]string{itoa(a), itoa(b), itoa(c), itoa(d)}, ".")
		forms := []string{itoa(v), "0x" + hex(v), "0" + oct(v), itoa(a) + "." + itoa(v&0xffffff), "0x" + hex(a) + ".0" + oct(b) + "." + itoa(v&0xffff)}
		for _, f := range forms {
			if got, err := Host(f); err != nil || got != want {
				t.Fatalf("Host(%q) = %q, %v; want %q", f, got, err, want)
			}
		}
	}
}

func itoa(v uint32) string { return formatUint(uint64(v), 10) }
func hex(v uint32) string  { return formatUint(uint64(v), 16) }
func oct(v uint32) string  { return formatUint(uint64(v), 8) }
func formatUint(v uint64, base uint64) string {
	if v == 0 {
		return "0"
	}
	var b []byte
	for ; v > 0; v /= base {
		b = append([]byte{"0123456789abcdef"[v%base]}, b...)
	}
	return string(b)
}

func mustCompile(t *testing.T, r contract.NavigationRules) *Policy {
	t.Helper()
	v, err := Validate(r)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Compile(&contract.NavigationPolicy{Layers: []contract.NavigationRules{v}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestWebSocketRules pins what the proxy can enforce on a tunnel: WebSockets
// arrive as CONNECT host:port, the same as https.
func TestWebSocketRules(t *testing.T) {
	for raw, want := range map[string]string{
		`{"blockedUrls":["wss://evil.example/*"]}`: "WebSocket scheme",
		`{"blockedUrls":["ws://*"]}`:               "WebSocket scheme",
		`{"allowedUrls":["wss://a.example/*"]}`:    "WebSocket scheme",
		`{"allowedUrls":["https://*"]}`:            "must use *://",
		`{"allowedUrls":["http://a.example/x"]}`:   "must use *://",
	} {
		if _, err := Decode([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Decode(%s) = %v, want %q", raw, err, want)
		}
	}
	for _, raw := range []string{`{"allowedUrls":["*://*"]}`, `{"blockedUrls":["https://evil.example/*","http://*"]}`} {
		if _, err := Decode([]byte(raw)); err != nil {
			t.Errorf("Decode(%s): %v", raw, err)
		}
	}
	block := mustCompile(t, contract.NavigationRules{BlockedURLs: []string{"https://evil.example/*", "*://bad.example:8443", "http://plain.example/*", "https://part.example/x/*"}})
	for _, tc := range []struct {
		host string
		port int
		ok   bool
	}{
		{"evil.example", 443, false}, // https or wss
		{"evil.example", 80, false},  // ws: over-blocked, never under
		{"evil.example", 9000, false},
		{"bad.example", 8443, false},
		{"bad.example", 443, true},
		{"plain.example", 443, true}, // an http-only entry leaves tunnels alone
		{"part.example", 443, true},  // a path entry is left to the interceptor
		{"good.example", 443, true},
	} {
		if got := block.Tunnel(tc.host, tc.port).Allowed(); got != tc.ok {
			t.Errorf("Tunnel(%s:%d) allowed=%v, want %v", tc.host, tc.port, got, tc.ok)
		}
	}
	if !block.Host("evil.example").Allowed() {
		t.Error("an https entry must not refuse plain http by host")
	}
	allow := mustCompile(t, contract.NavigationRules{AllowedURLs: []string{"*://docs.example/*"}})
	if !allow.Tunnel("docs.example", 443).Allowed() || allow.Tunnel("other.example", 443).Allowed() {
		t.Error("allowedUrls hosts at the tunnel")
	}
	var none *Policy
	if !none.Tunnel("a.example", 443).Allowed() {
		t.Error("nil policy")
	}
}

func TestAllowedDomainsRefusePublicSuffixes(t *testing.T) {
	for _, d := range []string{"*.co.uk", "co.uk", "*.github.io", "com", "*.CO.UK."} {
		if _, err := Compile(&contract.NavigationPolicy{Layers: []contract.NavigationRules{{AllowedDomains: []string{d}}}}); err == nil || !strings.Contains(err.Error(), "public suffix") {
			t.Errorf("allowedDomains %q: %v", d, err)
		}
		// Blocking a whole suffix is broad in the safe direction.
		if _, err := Compile(&contract.NavigationPolicy{Layers: []contract.NavigationRules{{BlockedDomains: []string{d}}}}); err != nil {
			t.Errorf("blockedDomains %q: %v", d, err)
		}
	}
	if _, err := Compile(&contract.NavigationPolicy{Layers: []contract.NavigationRules{{AllowedDomains: []string{"*.example.co.uk", "user.github.io"}}}}); err != nil {
		t.Error(err)
	}
}
