// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package navpolicy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/hostmatch"
)

// MaxEntries bounds each list of a policy layer.
const MaxEntries = 500

// MaxDownloadBytes bounds a policy's download cap (1 TiB).
const MaxDownloadBytes = 1 << 40

// Decision explains a refusal. The zero Decision allows.
type Decision struct {
	Kind string // contract.ViolationDomain or contract.ViolationURL
	Rule string // the entry, or the list, that refused
}

// Allowed reports whether nothing refused.
func (d Decision) Allowed() bool { return d.Kind == "" }

type layer struct {
	allowDomains, blockDomains []domainRule
	allowURLs, blockURLs       []pattern
}

// Policy is a compiled contract.NavigationPolicy. A nil *Policy allows all.
type Policy struct {
	layers []layer
}

// Compile validates every layer of p. A nil p compiles to nil.
func Compile(p *contract.NavigationPolicy) (*Policy, error) {
	if p == nil {
		return nil, nil
	}
	out := &Policy{}
	for i, rules := range p.Layers {
		l, err := compileLayer(rules)
		if err != nil {
			return nil, fmt.Errorf("navigation policy layer %d: %w", i, err)
		}
		out.layers = append(out.layers, l)
	}
	return out, nil
}

func compileLayer(r contract.NavigationRules) (layer, error) {
	var l layer
	for _, list := range []struct {
		name  string
		in    []string
		out   *[]domainRule
		allow bool
	}{{"allowedDomains", r.AllowedDomains, &l.allowDomains, true}, {"blockedDomains", r.BlockedDomains, &l.blockDomains, false}} {
		if len(list.in) > MaxEntries {
			return l, fmt.Errorf("%s accepts at most %d entries", list.name, MaxEntries)
		}
		for _, d := range list.in {
			rule, err := parseDomain(d, list.allow)
			if errors.Is(err, hostmatch.ErrPublicSuffix) {
				return l, fmt.Errorf("%s entry %q allows every site under a public suffix; list the sites instead", list.name, d)
			}
			if err != nil {
				return l, fmt.Errorf("%s entry %q is not a host name such as example.com or *.example.com, or an IP address", list.name, d)
			}
			*list.out = append(*list.out, rule)
		}
	}
	for _, list := range []struct {
		name string
		in   []string
		out  *[]pattern
	}{{"allowedUrls", r.AllowedURLs, &l.allowURLs}, {"blockedUrls", r.BlockedURLs, &l.blockURLs}} {
		if len(list.in) > MaxEntries {
			return l, fmt.Errorf("%s accepts at most %d entries", list.name, MaxEntries)
		}
		for _, s := range list.in {
			p, err := parsePattern(s)
			if err == nil {
				err = enforceable(list.name, p)
			}
			if err != nil {
				return l, fmt.Errorf("%s entry %q %s", list.name, s, err.Error())
			}
			*list.out = append(*list.out, p)
		}
	}
	switch r.Downloads {
	case "", "allow", "block":
	default:
		return l, errors.New("downloads must be allow or block")
	}
	if r.MaxDownloadBytes < 0 || r.MaxDownloadBytes > MaxDownloadBytes {
		return l, errors.New("maxDownloadBytes must be between 0 and 1099511627776")
	}
	return l, nil
}

// enforceable refuses URL patterns the session cannot enforce as written.
// Chromium sends a WebSocket (ws or wss) through the egress proxy as a tunnel
// to host:port, and the request interceptor never pauses one, so only the
// host and port of a WebSocket can be checked: never its path, and a wss
// tunnel looks the same as an https one.
func enforceable(list string, p pattern) error {
	switch {
	case p.scheme == "ws" || p.scheme == "wss":
		return errors.New("uses a WebSocket scheme; WebSockets are checked by host only. " +
			"To refuse WebSockets to a host, block the whole host (*://host/* or https://host/*), which refuses every scheme")
	case list == "allowedUrls" && p.scheme != "":
		return errors.New("must use *:// as its scheme: WebSockets reach the proxy as a tunnel to host:port, " +
			"so an allowed https host cannot be told apart from wss on the same host. To refuse plain http, add http://* to blockedUrls")
	}
	return nil
}

// URLRules reports whether any layer has URL patterns, which only a request
// interceptor can enforce on HTTPS.
func (p *Policy) URLRules() bool {
	if p == nil {
		return false
	}
	for _, l := range p.layers {
		if len(l.allowURLs) > 0 || len(l.blockURLs) > 0 {
			return true
		}
	}
	return false
}

// Host decides a canonical host when only the host is known, as for a proxy
// tunnel: domain lists, allowed URL patterns (some pattern must name the
// host) and blocked patterns that cover a whole host.
func (p *Policy) Host(host string) Decision {
	if p == nil {
		return Decision{}
	}
	for _, l := range p.layers {
		for _, r := range l.blockDomains {
			if r.match(host) {
				return Decision{contract.ViolationDomain, r.raw}
			}
		}
		if len(l.allowDomains) > 0 && !slices.ContainsFunc(l.allowDomains, func(r domainRule) bool { return r.match(host) }) {
			return Decision{contract.ViolationDomain, "allowedDomains"}
		}
		if len(l.allowURLs) > 0 && !slices.ContainsFunc(l.allowURLs, func(u pattern) bool { return u.anyHost || u.host.match(host) }) {
			return Decision{contract.ViolationURL, "allowedUrls"}
		}
		for _, u := range l.blockURLs {
			if u.hostOnly() && (u.anyHost || u.host.match(host)) {
				return Decision{contract.ViolationURL, u.raw}
			}
		}
	}
	return Decision{}
}

// Tunnel decides a proxy tunnel (CONNECT) to host:port. A tunnel carries
// https or a WebSocket (ws or wss), which the proxy cannot tell apart, so on
// top of Host, a blockedUrls entry that covers a whole host refuses tunnels to
// it whatever its scheme, unless the entry names only plain http or another
// port.
func (p *Policy) Tunnel(host string, port int) Decision {
	if d := p.Host(host); !d.Allowed() || p == nil {
		return d
	}
	for _, l := range p.layers {
		for _, u := range l.blockURLs {
			if u.scheme != "http" && u.wholeHost() && (u.port == 0 || u.port == port) && (u.anyHost || u.host.match(host)) {
				return Decision{contract.ViolationURL, u.raw}
			}
		}
	}
	return Decision{}
}

// URL decides a canonical request URL against every rule.
func (p *Policy) URL(u URL) Decision {
	if d := p.Host(u.Host); !d.Allowed() || p == nil {
		return d
	}
	for _, l := range p.layers {
		for _, b := range l.blockURLs {
			if b.match(u) {
				return Decision{contract.ViolationURL, b.raw}
			}
		}
		if len(l.allowURLs) > 0 && !slices.ContainsFunc(l.allowURLs, func(a pattern) bool { return a.match(u) }) {
			return Decision{contract.ViolationURL, "allowedUrls"}
		}
	}
	return Decision{}
}

// Check decides a raw request URL. URLs that are not http, https, ws or wss
// (data:, blob:, about:) do not reach the network and are allowed here; an
// unparsable network URL is refused.
func (p *Policy) Check(raw string) Decision {
	if p == nil {
		return Decision{}
	}
	u, err := ParseURL(raw)
	if err != nil {
		if errors.Is(err, errNotNetwork) {
			return Decision{}
		}
		return Decision{contract.ViolationURL, "invalid URL"}
	}
	return p.URL(u)
}

// Validate checks one layer and returns it in canonical form: domains and
// pattern hosts lowercased and in punycode, duplicates removed.
func Validate(r contract.NavigationRules) (contract.NavigationRules, error) {
	l, err := compileLayer(r)
	if err != nil {
		return r, err
	}
	out := contract.NavigationRules{Downloads: r.Downloads, MaxDownloadBytes: r.MaxDownloadBytes}
	for _, d := range l.allowDomains {
		out.AllowedDomains = appendNew(out.AllowedDomains, d.raw)
	}
	for _, d := range l.blockDomains {
		out.BlockedDomains = appendNew(out.BlockedDomains, d.raw)
	}
	for _, p := range l.allowURLs {
		out.AllowedURLs = appendNew(out.AllowedURLs, p.raw)
	}
	for _, p := range l.blockURLs {
		out.BlockedURLs = appendNew(out.BlockedURLs, p.raw)
	}
	return out, nil
}

func appendNew(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// Decode strictly reads one layer from JSON: unknown fields, wrong types and
// trailing data are errors.
func Decode(raw []byte) (contract.NavigationRules, error) {
	var r contract.NavigationRules
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return r, errors.New("must be a JSON object")
	}
	if err := dec.Decode(&r); err != nil {
		var field *json.UnmarshalTypeError
		switch {
		case errors.As(err, &field):
			return r, fmt.Errorf("field %s has the wrong type", field.Field)
		default:
			return r, fmt.Errorf("is invalid: %s", jsonReason(err))
		}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return r, errors.New("must be a single JSON object")
	}
	return Validate(r)
}

// jsonReason keeps the decoder's message for unknown fields, which names the
// field, and hides others that may quote input.
func jsonReason(err error) string {
	if msg := err.Error(); len(msg) < 200 && bytes.HasPrefix([]byte(msg), []byte("json: unknown field")) {
		return msg[len("json: "):]
	}
	return "malformed JSON"
}

// Empty reports whether a layer imposes nothing.
func Empty(r contract.NavigationRules) bool {
	return len(r.AllowedDomains)+len(r.BlockedDomains)+len(r.AllowedURLs)+len(r.BlockedURLs) == 0 &&
		r.Downloads != "block" && r.MaxDownloadBytes == 0
}

// Effective layers a session's override on its project's policy. Either may
// be nil; the result is nil when neither imposes anything.
func Effective(project, session *contract.NavigationRules) *contract.NavigationPolicy {
	p := &contract.NavigationPolicy{}
	for _, l := range []*contract.NavigationRules{project, session} {
		if l != nil && !Empty(*l) {
			p.Layers = append(p.Layers, *l)
		}
	}
	if len(p.Layers) == 0 {
		return nil
	}
	return p
}
