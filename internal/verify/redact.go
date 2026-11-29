// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Mask replaces a redacted value in proof files.
const Mask = "[redacted]"

// secretPattern is a common key or token shape. value is the capture group
// holding the secret itself (0: the whole match). Every match holds one of
// needs (in folded text when fold is set), so a text holding none of them is
// skipped without running re, which is slow on large files.
type secretPattern struct {
	kind  string
	re    *regexp.Regexp
	value int
	needs []string
	fold  bool
}

// secretPatterns mirror the pr-proof convention's checks, plus a few common
// shapes. The proof scan refuses any file that still matches one after
// redaction.
var secretPatterns = []secretPattern{
	{"private key block", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`), 0, []string{"-----BEGIN "}, false},
	{"AWS access key ID", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), 0, []string{"AKIA", "ASIA"}, false},
	{"GitHub token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{22,})`), 0,
		[]string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}, false},
	{"API key (sk-...)", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`), 0, []string{"sk-"}, false},
	{"Stripe key", regexp.MustCompile(`\b[rs]k_(?:live|test)_[0-9A-Za-z]{16,}`), 0, []string{"k_live_", "k_test_"}, false},
	{"Google API key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`), 0, []string{"AIza"}, false},
	{"Slack token", regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`), 0, []string{"xox"}, false},
	{"JSON web token", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), 0, []string{"eyJ"}, false},
	{"bearer token", regexp.MustCompile(`(?i)\b(?:Bearer|Basic)\s+([A-Za-z0-9._~+/-]{16,}=*)`), 1, []string{"bearer", "basic"}, true},
	{"password field", regexp.MustCompile(`(?i)"?(?:password|passwd|secret|api[_-]?key|token)"?\s*[:=]\s*"([^"\s]{6,})"`), 1,
		[]string{"passw", "secret", "api", "token"}, true},
}

// folder lowercases text the way (?i) matches it: strings.ToLower, plus the
// two non-ASCII letters whose case folding reaches an ASCII one and that
// ToLower leaves alone (ſ is s; the Kelvin sign already lowers to k).
var folder = strings.NewReplacer("ſ", "s")

// candidates are the patterns text could match; foldedText is computed once.
func candidates(text string) []secretPattern {
	var out []secretPattern
	folded := ""
	for _, p := range secretPatterns {
		hay := text
		if p.fold {
			if folded == "" {
				folded = folder.Replace(strings.ToLower(text))
			}
			hay = folded
		}
		for _, n := range p.needs {
			if strings.Contains(hay, n) {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

// SecretsIn names the secret shapes found in text; empty means none.
func SecretsIn(text string) []string {
	var kinds []string
	for _, p := range candidates(text) {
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
	mu    sync.Mutex
	known []string
}

// list is the known secrets, longest first. Cells of a run add their
// sessions' keys while others redact, so readers take a snapshot.
func (s *scrubber) list() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.known
}

// add marks v, and its URL-escaped, JSON-escaped and base64 forms, as
// secret. Values under four characters would mask ordinary text, so they are
// only masked where a fill step typed them.
func (s *scrubber) add(v string) {
	if len(v) < 4 {
		return
	}
	forms := append([]string{v, url.QueryEscape(v), url.PathEscape(v)}, jsonEscaped(v)...)
	s.mu.Lock()
	defer s.mu.Unlock()
	known := slices.Clone(s.known)
	for _, f := range append(forms, base64Forms(v)...) {
		if !slices.Contains(known, f) {
			known = append(known, f)
		}
	}
	// Longest first, so a value that contains another is masked whole.
	slices.SortFunc(known, func(a, b string) int { return len(b) - len(a) })
	s.known = known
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

// base64Forms is v in standard and URL-safe base64: whole, and the part of
// its encoding that stays the same wherever v sits inside a longer encoded
// value (such as user:password in a Basic auth header), for each of the
// three ways v can line up with base64's 3-byte groups. Parts under eight
// characters are left out, as they would match ordinary text.
func base64Forms(v string) []string {
	var out []string
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		out = append(out, enc.EncodeToString([]byte(v)))
		raw := enc.WithPadding(base64.NoPadding)
		for k := range 3 {
			b := append(make([]byte, k), v...)
			e := raw.EncodeToString(b)
			// Characters from (8k+5)/6 on carry no bits of the k bytes
			// before v; those up to 8*len(b)/6 carry none of what follows.
			if start, end := (8*k+5)/6, 8*len(b)/6; end-start >= 8 {
				out = append(out, e[start:end])
			}
		}
	}
	return out
}

// trimPartial drops the end of text when it is the start of a known secret,
// so text cut at a length limit never ends with part of one.
func (s *scrubber) trimPartial(text string) string {
	for changed := true; changed; {
		changed = false
		for _, k := range s.list() {
			for n := min(len(k)-1, len(text)); n > 0; n-- {
				if strings.HasSuffix(text, k[:n]) {
					text, changed = text[:len(text)-n], true
					break
				}
			}
		}
	}
	return text
}

// cut redacts text, then shortens it to at most n bytes (plus "..."), on a
// character boundary. Redacting first means a secret that crosses the limit
// is masked whole instead of keeping its first characters.
func (s *scrubber) cut(text string, n int) string {
	return truncate(s.text(text), n)
}

// knownIn reports whether text holds a known secret.
func (s *scrubber) knownIn(text string) bool {
	for _, k := range s.list() {
		if strings.Contains(text, k) {
			return true
		}
	}
	return false
}

var urlInText = regexp.MustCompile(`(?i)\b(?:https?|wss?)://[^\s"'<>\\]+`)

// text redacts a string.
func (s *scrubber) text(in string) string {
	for _, k := range s.list() {
		in = strings.ReplaceAll(in, k, Mask)
	}
	in = urlInText.ReplaceAllStringFunc(in, MaskURL)
	for _, p := range candidates(in) {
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
