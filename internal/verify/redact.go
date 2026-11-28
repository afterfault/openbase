// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Mask replaces a redacted value in proof files.
const Mask = "[redacted]"

// secretPattern is a common key or token shape. value is the capture group
// holding the secret itself (0: the whole match).
type secretPattern struct {
	kind  string
	re    *regexp.Regexp
	value int
}

// secretPatterns mirror the pr-proof convention's checks, plus a few common
// shapes. The proof scan refuses any file that still matches one after
// redaction.
var secretPatterns = []secretPattern{
	{"private key block", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`), 0},
	{"AWS access key ID", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), 0},
	{"GitHub token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{22,})`), 0},
	{"API key (sk-...)", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`), 0},
	{"Stripe key", regexp.MustCompile(`\b[rs]k_(?:live|test)_[0-9A-Za-z]{16,}`), 0},
	{"Google API key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`), 0},
	{"Slack token", regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`), 0},
	{"JSON web token", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), 0},
	{"bearer token", regexp.MustCompile(`(?i)\b(?:Bearer|Basic)\s+([A-Za-z0-9._~+/-]{16,}=*)`), 1},
	{"password field", regexp.MustCompile(`(?i)"?(?:password|passwd|secret|api[_-]?key|token)"?\s*[:=]\s*"([^"\s]{6,})"`), 1},
}

// SecretsIn names the secret shapes found in text; empty means none.
func SecretsIn(text string) []string {
	var kinds []string
	for _, p := range secretPatterns {
		for _, m := range p.re.FindAllStringSubmatch(text, -1) {
			if m[p.value] != Mask {
				kinds = append(kinds, p.kind)
				break
			}
		}
	}
	return kinds
}

// scrubber redacts what a run writes: values it knows are secret (the API
// key, the session's signing key, values typed from the environment), common
// secret shapes, and every query value in URLs.
type scrubber struct {
	known []string
}

// add marks v, and its URL- and JSON-escaped forms, as secret. Values under
// four characters would mask ordinary text, so they are only masked where a
// fill step typed them.
func (s *scrubber) add(v string) {
	if len(v) < 4 {
		return
	}
	for _, f := range append([]string{v, url.QueryEscape(v), url.PathEscape(v)}, jsonEscaped(v)...) {
		if !slices.Contains(s.known, f) {
			s.known = append(s.known, f)
		}
	}
	// Longest first, so a value that contains another is masked whole.
	slices.SortFunc(s.known, func(a, b string) int { return len(b) - len(a) })
}

// jsonEscaped is v as it appears inside a JSON string, the way Go's
// encoder writes it (with <, > and & escaped) and the way browsers do
// (without).
func jsonEscaped(v string) []string {
	b, _ := json.Marshal(v)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	plain := strings.TrimSuffix(buf.String(), "\n")
	return []string{string(b[1 : len(b)-1]), plain[1 : len(plain)-1]}
}

// knownIn reports whether text holds a known secret.
func (s *scrubber) knownIn(text string) bool {
	for _, k := range s.known {
		if strings.Contains(text, k) {
			return true
		}
	}
	return false
}

var urlInText = regexp.MustCompile(`(?i)\b(?:https?|wss?)://[^\s"'<>\\]+`)

// text redacts a string.
func (s *scrubber) text(in string) string {
	for _, k := range s.known {
		in = strings.ReplaceAll(in, k, Mask)
	}
	in = urlInText.ReplaceAllStringFunc(in, MaskURL)
	for _, p := range secretPatterns {
		in = p.re.ReplaceAllStringFunc(in, func(m string) string {
			if p.value == 0 {
				return Mask
			}
			sub := p.re.FindStringSubmatchIndex(m)
			return m[:sub[2*p.value]] + Mask + m[sub[2*p.value+1]:]
		})
	}
	return in
}

// json redacts every string (keys included) in a decoded JSON value.
func (s *scrubber) json(v any) any {
	switch t := v.(type) {
	case string:
		return s.text(t)
	case []any:
		for i := range t {
			t[i] = s.json(t[i])
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[s.text(k)] = s.json(x)
		}
		return out
	}
	return v
}

// MaskURL keeps a URL's scheme, host, path and query parameter names and
// masks the rest: every query value, the fragment and any user name or
// password. Proof readers need where a request went, not its parameters,
// and a value is too easily a token (a signing key, an OAuth code) to keep.
func MaskURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		if i := strings.IndexAny(raw, "?#"); i >= 0 {
			return raw[:i] + "?" + Mask
		}
		return raw
	}
	if u.User != nil {
		u.User = url.User(Mask)
	}
	if u.RawQuery != "" {
		parts := strings.Split(u.RawQuery, "&")
		for i, p := range parts {
			k, _, ok := strings.Cut(p, "=")
			if ok || k != "" {
				parts[i] = k + "=" + url.QueryEscape(Mask)
			}
		}
		u.RawQuery = strings.Join(parts, "&")
	}
	// A fragment with values (#access_token=...) is masked; a plain route
	// such as the dashboard's #/p/ID/s/ID is kept.
	if strings.ContainsAny(u.Fragment, "=&") || strings.ContainsAny(u.RawFragment, "=&") {
		u.Fragment, u.RawFragment = Mask, ""
	}
	return u.String()
}

// safeHeaders are the request headers whose values a network log keeps;
// every other value is masked. An allowlist, so a header name we have never
// seen (X-Whatever-Auth) is masked too.
var safeHeaders = map[string]bool{"accept": true, "accept-encoding": true, "accept-language": true, "cache-control": true,
	"content-length": true, "content-type": true, "origin": true, "pragma": true, "referer": true, "sec-fetch-dest": true,
	"sec-fetch-mode": true, "sec-fetch-site": true, "upgrade-insecure-requests": true, "user-agent": true}

// headers redacts a header map for a network log.
func (s *scrubber) headers(h map[string]any) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		val, _ := v.(string)
		name := strings.ToLower(k)
		switch {
		case !safeHeaders[name]:
			val = Mask
		case name == "referer" || name == "origin":
			val = MaskURL(val)
		}
		out[s.text(k)] = s.text(val)
	}
	return out
}
