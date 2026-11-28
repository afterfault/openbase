// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package navpolicy validates and evaluates navigation policies: the domain
// and URL rules a session's browser is held to. The API validates with it, the
// session agent's proxy and CDP interceptor enforce with it, and the gateway
// uses it to vet client commands that rewrite request URLs.
package navpolicy

import (
	"errors"

	"github.com/afterfault/openbase/internal/hostmatch"
)

// errHost means a host is not a valid DNS name or IP literal.
var errHost = errors.New("invalid host")

// Host canonicalises a URL host (hostmatch.Canonical): lowercase, no
// trailing dot, punycode for IDNs, and IP literals in one form.
func Host(raw string) (string, error) {
	h, err := hostmatch.Canonical(raw)
	if err != nil {
		return "", errHost
	}
	return h, nil
}

// IsIP reports whether a canonical host is an IP literal.
func IsIP(host string) bool { return hostmatch.IsIP(host) }

// domainRule is one allowed or blocked domain entry: "example.com" matches
// the domain and its subdomains, "*.example.com" only subdomains.
type domainRule struct {
	raw  string
	rule hostmatch.Rule
}

// parseDomain reads one entry. An entry of an allow list that covers a whole
// public suffix ("*.co.uk", "com") is refused, because it allows every site
// under it; block lists and URL patterns may be that broad.
func parseDomain(entry string, allow bool) (domainRule, error) {
	r, err := hostmatch.ParseRule(entry, hostmatch.Options{BareCoversSubdomains: true, AllowPublicSuffix: !allow})
	if err != nil {
		return domainRule{}, err
	}
	return domainRule{raw: r.String(), rule: r}, nil
}

// match reports whether a canonical host matches the rule.
func (r domainRule) match(host string) bool { return r.rule.Match(host) }
