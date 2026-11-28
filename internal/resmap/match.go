// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package resmap

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
)

// Matcher answers requests from a map. Exact entries win over patterns.
// Entries with the same method, URL and body digest are served in the order
// they were stored; once all were served the last one repeats, so a page that
// polls an endpoint sees the recorded sequence and then its final state.
type Matcher struct {
	mu       sync.Mutex
	exact    map[string][]int // method + " " + key -> entry indexes in order
	patterns []int
	served   map[string]int // exact group key -> times served
	m        *Map
	key      []byte
}

// NewMatcher indexes m. key is the project's body key (BodyDigest), which
// entries with a BodyHMAC need; nil matches them never.
func NewMatcher(m *Map, key []byte) *Matcher {
	x := &Matcher{exact: map[string][]int{}, served: map[string]int{}, m: m, key: key}
	for i, e := range m.Entries {
		if e.Pattern {
			x.patterns = append(x.patterns, i)
			continue
		}
		k := e.Method + " " + e.URL
		x.exact[k] = append(x.exact[k], i)
	}
	return x
}

// Match returns the entry and body for a request, or ok false. body is the
// request body, nil without one.
func (x *Matcher) Match(method, rawURL string, body []byte) (Entry, []byte, bool) {
	method = strings.ToUpper(method)
	key, err := Key(rawURL)
	if err != nil {
		return Entry{}, nil, false
	}
	var bodySHA256, bodyHMAC string
	if body != nil {
		sum := sha256.Sum256(body)
		bodySHA256 = hex.EncodeToString(sum[:])
		if x.key != nil {
			bodyHMAC = BodyDigest(x.key, body)
		}
	}
	names := func(e Entry) bool {
		return (e.BodySHA256 != "" && e.BodySHA256 == bodySHA256) || (e.BodyHMAC != "" && e.BodyHMAC == bodyHMAC)
	}
	anyBody := func(e Entry) bool { return e.BodySHA256 == "" && e.BodyHMAC == "" }
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, m := range []string{method, "*"} {
		list := x.exact[m+" "+key]
		if len(list) == 0 {
			continue
		}
		// Entries that name this body first, then the ones for any body.
		var pick []int
		for _, i := range list {
			if names(x.m.Entries[i]) {
				pick = append(pick, i)
			}
		}
		group := m + " " + key + " " + bodySHA256
		if len(pick) == 0 {
			for _, i := range list {
				if anyBody(x.m.Entries[i]) {
					pick = append(pick, i)
				}
			}
			group = m + " " + key
		}
		if len(pick) == 0 {
			continue
		}
		n := x.served[group]
		x.served[group] = n + 1
		e := x.m.Entries[pick[min(n, len(pick)-1)]]
		return e, x.m.Bodies[e.Body], true
	}
	for _, i := range x.patterns {
		e := x.m.Entries[i]
		if (e.Method == "*" || e.Method == method) && (anyBody(e) || names(e)) && Glob(e.URL, key) {
			return e, x.m.Bodies[e.Body], true
		}
	}
	return Entry{}, nil, false
}

// Glob reports whether s matches pattern, where each * matches any run of
// characters (none included) and a leading "*://" matches http and https.
func Glob(pattern, s string) bool {
	if rest, ok := strings.CutPrefix(pattern, "*://"); ok {
		return Glob("http://"+rest, s) || Glob("https://"+rest, s)
	}
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(s, p)
		if i < 0 {
			return false
		}
		s = s[i+len(p):]
	}
	return strings.HasSuffix(s, last)
}
