// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package hostmatch is the one host and wildcard matcher. Reviews kept
// finding hand-written checks that disagreed with the URL parser the browser
// uses (a trailing dot, upper case, punycode, "0x7f.1" for 127.0.0.1, a port
// left on), wildcards that covered a whole public suffix ("*.co.uk",
// "*.github.io"), and lists that matched everything when they were empty
// (bug classes 3 and 7). Everything here works on canonical hosts
// (Canonical), refuses entries over a public suffix unless the list is a
// block list, and fails closed: a nil or empty List, or a host that does
// not parse, matches nothing.
//
// Entries are "example.com", "*.example.com" or an IP literal. "*.example.com"
// matches subdomains only. Whether a bare "example.com" also matches its
// subdomains is the list's choice (Options.BareCoversSubdomains), because
// the APIs that use this package documented it both ways before it existed.
//
// The guardrails check (scripts/guardrails) refuses strings.HasSuffix on
// hosts outside this package; see docs/guardrails.md.
package hostmatch

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// IsIP reports whether a canonical host is an IP literal.
func IsIP(host string) bool {
	_, err := netip.ParseAddr(host)
	return err == nil
}

// Under reports whether host is domain or one of its subdomains. Both are
// canonicalised first; an IP literal matches only itself, and anything that
// does not parse matches nothing.
func Under(host, domain string) bool {
	h, err := Canonical(host)
	if err != nil {
		return false
	}
	d, err := Canonical(domain)
	if err != nil {
		return false
	}
	return under(h, d)
}

func under(h, d string) bool {
	if IsIP(h) || IsIP(d) {
		return h == d
	}
	return h == d || (len(h) > len(d) && strings.HasSuffix(h, d) && h[len(h)-len(d)-1] == '.')
}

// Options configure how a list reads its entries.
type Options struct {
	// BareCoversSubdomains makes "example.com" match its subdomains too.
	// Without it, a bare entry is that one host.
	BareCoversSubdomains bool
	// AllowPublicSuffix accepts entries that cover every site under a public
	// suffix ("*.co.uk", or "co.uk" with BareCoversSubdomains). Only block
	// lists, where broad is the safe direction, and lists the API has
	// already validated should set it.
	AllowPublicSuffix bool
}

// ErrPublicSuffix is returned for an entry that covers a whole public suffix.
var ErrPublicSuffix = errors.New("covers every site under a public suffix")

// Rule is one compiled entry.
type Rule struct {
	name string
	// sub: subdomains match; apex: name itself matches.
	sub, apex bool
	raw       string
}

// ParseRule compiles one entry: "example.com", "*.example.com" or an IP
// literal ("10.0.0.1", "[::1]" or "::1"). Spaces around it are ignored.
func ParseRule(entry string, o Options) (Rule, error) {
	s := strings.TrimSpace(entry)
	r := Rule{apex: true, sub: o.BareCoversSubdomains}
	wild := false
	if rest, ok := strings.CutPrefix(s, "*."); ok {
		s, wild = rest, true
		r.apex, r.sub = false, true
	}
	if s == "" || strings.ContainsAny(s, "*/?#@") || (strings.Contains(s, ":") && !strings.HasPrefix(s, "[") && !IsIP(s)) {
		return Rule{}, errHost
	}
	name, err := Canonical(s)
	if err != nil {
		return Rule{}, errHost
	}
	if IsIP(name) {
		if wild {
			return Rule{}, errHost
		}
		r.sub = false
	}
	if !o.AllowPublicSuffix && r.sub && coversSuffix(name, wild) {
		return Rule{}, ErrPublicSuffix
	}
	r.name, r.raw = name, name
	if wild {
		r.raw = "*." + name
	}
	return r, nil
}

// coversSuffix reports whether matching name's subdomains would cover a
// whole public suffix. A wildcard over any suffix does ("*.com",
// "*.github.io", "*.localhost"). A bare entry that covers its subdomains
// does when the suffix is ICANN's or has more than one label ("com",
// "co.uk", "github.io"); a single-label private name such as "localhost" or
// "internal" is one site.
func coversSuffix(name string, wild bool) bool {
	ps, icann := publicsuffix.PublicSuffix(name)
	if ps != name {
		return false
	}
	return wild || icann || strings.Contains(name, ".")
}

// Match reports whether a canonical host matches the rule.
func (r Rule) Match(host string) bool {
	if r.name == "" {
		return false
	}
	if host == r.name {
		return r.apex
	}
	return r.sub && !IsIP(host) && under(host, r.name)
}

// String is the canonical entry ("*.example.com", "example.com", "::1").
func (r Rule) String() string { return r.raw }

// List is a compiled host list. The nil List matches nothing.
type List struct {
	rules []Rule
	exact map[string]bool
}

// MaxEntries is the most entries one list accepts.
const MaxEntries = 1000

// Compile reads a host list. It returns an error naming the first entry
// that is not a host name, a wildcard or an IP literal, or that covers a
// public suffix the options do not allow. An empty list compiles to one
// that matches nothing.
func Compile(entries []string, o Options) (*List, error) {
	if len(entries) > MaxEntries {
		return nil, fmt.Errorf("a host list accepts at most %d entries", MaxEntries)
	}
	l := &List{exact: map[string]bool{}}
	seen := map[string]bool{}
	for _, e := range entries {
		r, err := ParseRule(e, o)
		if errors.Is(err, ErrPublicSuffix) {
			return nil, fmt.Errorf("%q %w; list the sites instead", e, err)
		}
		if err != nil {
			return nil, fmt.Errorf("%q is not a host name such as example.com or *.example.com, or an IP address", e)
		}
		if seen[r.raw] {
			continue
		}
		seen[r.raw] = true
		l.rules = append(l.rules, r)
		if r.apex && !r.sub {
			l.exact[r.name] = true
		}
	}
	return l, nil
}

// MustCompile is Compile for fixed lists in the source; it panics on error.
func MustCompile(entries []string, o Options) *List {
	l, err := Compile(entries, o)
	if err != nil {
		panic(err)
	}
	return l
}

// Empty reports whether the list has no entries (and so matches nothing).
func (l *List) Empty() bool { return l == nil || len(l.rules) == 0 }

// Entries returns the canonical entries, in order.
func (l *List) Entries() []string {
	if l == nil {
		return nil
	}
	out := make([]string, len(l.rules))
	for i, r := range l.rules {
		out[i] = r.raw
	}
	return out
}

// Match canonicalises host and reports whether an entry matches it. A host
// that does not parse, and any host on an empty list, does not match.
func (l *List) Match(host string) bool {
	if l.Empty() {
		return false
	}
	h, err := Canonical(host)
	if err != nil {
		return false
	}
	if l.exact[h] {
		return true
	}
	for _, r := range l.rules {
		if r.Match(h) {
			return true
		}
	}
	return false
}

// MatchURL reports whether raw is an absolute URL with a host the list
// matches. URLs with a user name or password never match: "a.test@b.test"
// is easy to misread. The scheme is the caller's to check.
func (l *List) MatchURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" {
		return false
	}
	return l.Match(u.Hostname())
}

// Origin is scheme://host[:port] with the scheme lower-cased, the host
// canonical (lowercase, punycode, no trailing dot, one IP form) and the
// default port dropped, so two spellings of one origin compare equal. A
// host that does not parse is kept lower-cased, so it still compares
// unequal to every real origin.
func Origin(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host, err := Canonical(u.Hostname())
	if err != nil {
		host = strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	}
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") || (scheme == "ws" && port == "80") || (scheme == "wss" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host
}
