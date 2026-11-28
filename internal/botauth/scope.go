// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package botauth

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/afterfault/openbase/internal/navpolicy"
	"golang.org/x/net/publicsuffix"
)

// MaxScopeHosts is the most host entries one scope accepts.
const MaxScopeHosts = 100

// Scope says which requests are signed. A host entry is an exact host name
// or IP address ("example.com" signs example.com only), or "*.example.com",
// which signs every subdomain of example.com but not example.com itself.
// Only https and wss requests are signed: a signature sent in the clear
// could be copied and replayed over https within its lifetime, because it
// covers the authority but not the scheme.
type Scope struct {
	all      bool
	insecure bool // also plain http to IP-literal hosts; tests only
	exact    map[string]bool
	sub      []string // ".example.com" for "*.example.com"
	hosts    []string
}

// NewScope compiles a scope: every https host when all is set, otherwise
// the listed hosts. It returns an error naming the first invalid entry.
func NewScope(all bool, hosts []string) (*Scope, error) {
	s := &Scope{all: all, exact: map[string]bool{}}
	if all {
		if len(hosts) > 0 {
			return nil, errors.New("scope \"all\" takes no host list")
		}
		return s, nil
	}
	canon, err := CanonicalHosts(hosts)
	if err != nil {
		return nil, err
	}
	for _, h := range canon {
		if rest, ok := strings.CutPrefix(h, "*."); ok {
			s.sub = append(s.sub, "."+rest)
		} else {
			s.exact[h] = true
		}
	}
	s.hosts = canon
	return s, nil
}

// CanonicalHosts validates scope entries and returns them canonicalised
// (lowercase, punycode, one IP form), without duplicates, in order.
func CanonicalHosts(hosts []string) ([]string, error) {
	if len(hosts) > MaxScopeHosts {
		return nil, fmt.Errorf("scope accepts at most %d hosts", MaxScopeHosts)
	}
	out := make([]string, 0, len(hosts))
	seen := map[string]bool{}
	for _, raw := range hosts {
		h, wild := strings.TrimSpace(raw), false
		if rest, ok := strings.CutPrefix(h, "*."); ok {
			h, wild = rest, true
		}
		bad := fmt.Errorf("scope entry %q is not a host name such as example.com or *.example.com, or an IP address", raw)
		if h == "" || strings.ContainsAny(h, "*/?#@") {
			return nil, bad
		}
		name, err := navpolicy.Host(h)
		if err != nil || (wild && navpolicy.IsIP(name)) || (!navpolicy.IsIP(name) && strings.Contains(h, ":") && !strings.HasPrefix(h, "[")) {
			return nil, bad
		}
		if wild {
			// "*.com" or "*.github.io" would sign for every site under a
			// public suffix; only scope "all" may be that broad.
			if suffix, _ := publicsuffix.PublicSuffix(name); suffix == name {
				return nil, fmt.Errorf("scope entry %q covers every site under the public suffix %q; list the sites, or use scope \"all\" to sign for every host", raw, name)
			}
			name = "*." + name
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out, nil
}

// AllowInsecureHTTP makes the scope also sign plain-http requests to
// IP-literal hosts in it (or any IP-literal host with scope "all"). It is
// for test sites without TLS (OPENBASE_BOTAUTH_INSECURE_HTTP), never for
// production: such a signature can be replayed over https.
func (s *Scope) AllowInsecureHTTP() {
	if s != nil {
		s.insecure = true
	}
}

// All reports whether the scope signs every https host.
func (s *Scope) All() bool { return s != nil && s.all }

// Hosts returns the canonical host entries.
func (s *Scope) Hosts() []string {
	if s == nil {
		return nil
	}
	return append([]string(nil), s.hosts...)
}

// Empty reports whether the scope signs nothing.
func (s *Scope) Empty() bool { return s == nil || (!s.all && len(s.hosts) == 0) }

// Match reports whether a request to raw (an absolute URL) is signed.
func (s *Scope) Match(raw string) bool {
	if s.Empty() {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	if u.Scheme != "https" && u.Scheme != "wss" && (u.Scheme != "http" || !s.insecure) {
		return false
	}
	host, err := navpolicy.Host(u.Hostname())
	if err != nil || (u.Scheme == "http" && !navpolicy.IsIP(host)) {
		return false
	}
	if s.all {
		return true
	}
	if s.exact[host] {
		return true
	}
	if navpolicy.IsIP(host) {
		return false
	}
	for _, suffix := range s.sub {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// Patterns are CDP Fetch URL patterns that pause at least every request
// Match accepts that CDP Fetch can see (it never sees WebSocket handshakes).
// They can pause more; Match decides.
func (s *Scope) Patterns() []string {
	if s.Empty() {
		return nil
	}
	if s.all {
		if s.insecure {
			return []string{"https://*", "http://*"}
		}
		return []string{"https://*"}
	}
	var out []string
	for _, h := range s.hosts {
		ip := navpolicy.IsIP(h)
		if ip && strings.Contains(h, ":") {
			h = "[" + h + "]"
		}
		h = strings.NewReplacer("\\", "\\\\", "?", "\\?").Replace(h) // "*." stays a wildcard
		// "h*" also covers a port, a trailing dot and the bare authority.
		out = append(out, "https://"+h+"*")
		if ip && s.insecure {
			out = append(out, "http://"+h+"*")
		}
	}
	return out
}
