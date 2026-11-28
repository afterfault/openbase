// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package redact masks credentials in the request data OpenBase shows or
// stores: header values, query parameters and body fields whose names look
// like they carry one. HAR exports, network logs, resource map reports and
// recorded resource maps share these rules.
package redact

import (
	"net/url"
	"regexp"
	"strings"
)

// Mask replaces a redacted value.
const Mask = "[redacted]"

// headers are always masked, whatever the secretHeader pattern says.
var headers = map[string]bool{"authorization": true, "cookie": true, "set-cookie": true, "set-cookie2": true, "proxy-authorization": true,
	"x-bb-api-key": true, "x-api-key": true, "api-key": true, "x-csrf-token": true, "x-xsrf-token": true}

// secretHeader matches header names beyond the fixed list.
var secretHeader = regexp.MustCompile(`(?i)token|secret|api-?key|auth|session|signature|credential|password`)

// Field matches query parameter and body field names that carry a secret.
var Field = regexp.MustCompile(`(?i)^(code|key|sig|signature|otp|pin|cvv|cvc|ssn)$|pass|pwd|secret|token|api.?key|auth|credential|signature|session|card.?num|^x-amz-|^x-goog-`)

// Header reports whether a header's value should be masked.
func Header(name string) bool {
	name = strings.ToLower(name)
	return headers[name] || secretHeader.MatchString(name)
}

// Query masks secret values in a query string, keeping its order.
func Query(q string) string {
	if q == "" {
		return q
	}
	parts := strings.Split(q, "&")
	for i, p := range parts {
		k, _, ok := strings.Cut(p, "=")
		name, err := url.QueryUnescape(k)
		if err != nil {
			name = k
		}
		if ok && Field.MatchString(name) {
			parts[i] = k + "=" + url.QueryEscape(Mask)
		}
	}
	return strings.Join(parts, "&")
}

// URL masks secret query parameters and any userinfo in a URL.
func URL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		if i := strings.Index(raw, "?"); i >= 0 {
			return raw[:i] + "?" + Mask
		}
		return raw
	}
	if u.User != nil {
		u.User = url.User(Mask)
	}
	u.RawQuery = Query(u.RawQuery)
	return u.String()
}
