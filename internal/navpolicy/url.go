// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package navpolicy

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// URL is a request URL in the canonical form patterns are matched against.
type URL struct {
	Scheme, Host string
	Port         int
	// Path has unreserved percent escapes decoded, other escapes in upper
	// case and dot segments removed; Query has the same escaping.
	Path, Query string
}

// errNotNetwork means a URL does not reach the network through the proxy.
var errNotNetwork = errors.New("not a network URL")

var defaultPorts = map[string]int{"http": 80, "ws": 80, "https": 443, "wss": 443}

// ParseURL canonicalises an absolute http, https, ws or wss URL.
func ParseURL(raw string) (URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return URL{}, err
	}
	c := URL{Scheme: strings.ToLower(u.Scheme)}
	def, ok := defaultPorts[c.Scheme]
	if !ok {
		return URL{}, errNotNetwork
	}
	if c.Host, err = Host(hostOf(u.Host)); err != nil {
		return URL{}, err
	}
	if c.Port, err = port(u.Port(), def); err != nil {
		return URL{}, err
	}
	c.Path = removeDots(escapes(u.EscapedPath()))
	if c.Path == "" {
		c.Path = "/"
	}
	c.Query = escapes(u.RawQuery)
	return c, nil
}

// hostOf strips the port from an authority, keeping IPv6 brackets.
func hostOf(authority string) string {
	if strings.HasPrefix(authority, "[") {
		if i := strings.IndexByte(authority, ']'); i >= 0 {
			return authority[:i+1]
		}
		return authority
	}
	if i := strings.LastIndexByte(authority, ':'); i >= 0 {
		return authority[:i]
	}
	return authority
}

// Port parses a port number, using def when it is empty.
func port(s string, def int) (int, error) {
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 || s[0] == '+' {
		return 0, errors.New("invalid port")
	}
	return n, nil
}

// String is the URL without query, for violation reports.
func (c URL) String() string {
	host := c.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if c.Port != defaultPorts[c.Scheme] {
		host += ":" + strconv.Itoa(c.Port)
	}
	return c.Scheme + "://" + host + c.Path
}

func unreserved(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '.' || b == '_' || b == '~'
}

func hexVal(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	}
	return 0, false
}

// escapes decodes percent escapes of unreserved characters, which servers
// treat as the characters themselves, and upper-cases the rest.
func escapes(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := hexVal(s[i+1])
			lo, ok2 := hexVal(s[i+2])
			if ok1 && ok2 {
				if c := hi<<4 | lo; unreserved(c) {
					b.WriteByte(c)
				} else {
					b.WriteString("%" + strings.ToUpper(s[i+1:i+3]))
				}
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// removeDots resolves "." and ".." segments (RFC 3986 section 5.2.4).
func removeDots(p string) string {
	if !strings.Contains(p, ".") {
		return p
	}
	segs := strings.Split(p, "/")
	out := make([]string, 0, len(segs))
	for i, s := range segs {
		last := i == len(segs)-1
		switch s {
		case ".":
			if last {
				out = append(out, "")
			}
		case "..":
			if len(out) > 1 {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, s)
		}
	}
	r := strings.Join(out, "/")
	if strings.HasPrefix(p, "/") && !strings.HasPrefix(r, "/") {
		r = "/" + r
	}
	return r
}

// pattern is one URL pattern: scheme://host[:port][/path[?query]], with "*"
// matching any run of characters in the path and query, "*" or "*.domain"
// as the host and "*" as the scheme.
type pattern struct {
	raw     string
	scheme  string // empty matches any network scheme
	anyHost bool
	host    domainRule
	port    int // 0 matches any
	path    string
	query   bool
}

func parsePattern(raw string) (pattern, error) {
	s := strings.TrimSpace(raw)
	p := pattern{raw: s}
	bad := func(why string) (pattern, error) { return pattern{}, errors.New(why) }
	if len(s) > 2048 {
		return bad("is longer than 2048 characters")
	}
	for _, c := range s {
		if c <= ' ' || c == 0x7f || c == '#' {
			return bad("contains a space, control character or fragment")
		}
	}
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok {
		return bad("must start with a scheme such as https://")
	}
	switch scheme = strings.ToLower(scheme); scheme {
	case "*":
	case "http", "https", "ws", "wss":
		p.scheme = scheme
	default:
		return bad("scheme must be http, https, ws, wss or *")
	}
	authority, tail := rest, ""
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		authority, tail = rest[:i], rest[i:]
	}
	host, portText := authority, ""
	if strings.HasPrefix(authority, "[") {
		i := strings.IndexByte(authority, ']')
		if i < 0 {
			return bad("has an unterminated IPv6 address")
		}
		host, portText = authority[:i+1], strings.TrimPrefix(authority[i+1:], ":")
		if authority[i+1:] != "" && !strings.HasPrefix(authority[i+1:], ":") {
			return bad("has an invalid host")
		}
	} else if i := strings.LastIndexByte(authority, ':'); i >= 0 {
		host, portText = authority[:i], authority[i+1:]
	}
	if portText != "" && portText != "*" {
		n, err := port(portText, 0)
		if err != nil {
			return bad("has an invalid port")
		}
		p.port = n
	}
	if host == "*" {
		p.anyHost = true
	} else {
		r, err := parseDomain(host, false)
		if err != nil {
			return bad("has an invalid host; use a name such as example.com or *.example.com")
		}
		p.host = r
	}
	switch {
	case tail == "":
		p.path = "*"
	case strings.HasPrefix(tail, "?"):
		tail = "/" + tail
		fallthrough
	default:
		path, query, hasQuery := strings.Cut(tail, "?")
		p.path = removeDots(escapes(path))
		if hasQuery {
			p.path += "?" + escapes(query)
			p.query = true
		}
	}
	return p, nil
}

func (p pattern) match(u URL) bool {
	if (p.scheme != "" && p.scheme != u.Scheme) || (p.port != 0 && p.port != u.Port) || (!p.anyHost && !p.host.match(u.Host)) {
		return false
	}
	target := u.Path
	if p.query {
		target += "?" + u.Query
	}
	return glob(p.path, target)
}

// wholeHost reports whether the pattern covers every path and query of its
// hosts ("*" and "/*" both do).
func (p pattern) wholeHost() bool {
	return (p.path == "*" || p.path == "/*") && !p.query
}

// hostOnly reports whether the pattern covers every URL of its hosts, so the
// proxy can enforce it where it sees only the host.
func (p pattern) hostOnly() bool {
	return p.scheme == "" && p.port == 0 && p.wholeHost()
}

// glob matches "*" against any run of characters. Literal segments are found
// left to right, which is exact for star-only patterns and linear in practice.
func glob(pat, s string) bool {
	parts := strings.Split(pat, "*")
	if len(parts) == 1 {
		return pat == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, mid := range parts[1 : len(parts)-1] {
		i := strings.Index(s, mid)
		if i < 0 {
			return false
		}
		s = s[i+len(mid):]
	}
	return len(s) >= len(last) && strings.HasSuffix(s, last)
}
