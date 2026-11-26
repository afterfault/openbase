// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package modal

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/netguard"
	"github.com/afterfault/openbase/internal/runtime"
)

// Egress is a sandbox's network allowlist at Modal's layer, under the agent's
// own egress proxy. Exactly one of the three is used: Block cuts all
// outbound traffic, Domains allows only those host names (and their
// subdomains when written *.name), CIDRs allows only those ranges.
type Egress struct {
	Block   bool
	CIDRs   []string
	Domains []string
}

// PublicIPv4 is every IPv4 range outside netguard.Ranges: the default CIDR
// allowlist, so private, loopback, link-local (cloud metadata) and other
// special ranges are unreachable at Modal's layer too. IPv6 is not listed,
// so it is blocked.
func PublicIPv4() []string {
	var deny []netip.Prefix
	for _, p := range netguard.Ranges {
		if p.Addr().Is4() {
			deny = append(deny, p)
		}
	}
	var out []string
	var walk func(p netip.Prefix)
	walk = func(p netip.Prefix) {
		for _, d := range deny {
			if d.Bits() <= p.Bits() && d.Contains(p.Addr()) {
				return // wholly denied
			}
		}
		overlaps := false
		for _, d := range deny {
			if p.Overlaps(d) {
				overlaps = true
				break
			}
		}
		if !overlaps {
			out = append(out, p.String())
			return
		}
		lo := netip.PrefixFrom(p.Addr(), p.Bits()+1)
		a := p.Addr().As4()
		bit := p.Bits()
		a[bit/8] |= 0x80 >> (bit % 8)
		hi := netip.PrefixFrom(netip.AddrFrom4(a), p.Bits()+1)
		walk(lo)
		walk(hi)
	}
	walk(netip.MustParsePrefix("0.0.0.0/0"))
	return out
}

// CheckPublic refuses CIDRs that reach into the ranges the egress guard
// denies: Modal cannot route to a private network, and allowing a special
// range (cloud metadata, for one) would widen what sessions may reach.
func CheckPublic(cidrs []string) error {
	for _, s := range cidrs {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return fmt.Errorf("%q is not a CIDR range", s)
		}
		if !p.Addr().Is4() {
			return fmt.Errorf("%s: the Modal runtime allows IPv4 ranges only", s)
		}
		for _, d := range netguard.Ranges {
			if p.Overlaps(d) {
				return fmt.Errorf("%s overlaps the denied range %s, which the Modal runtime cannot allow", s, d)
			}
		}
	}
	return nil
}

func unsupported(format string, a ...any) error {
	return fmt.Errorf("%w: modal runtime: %s", runtime.ErrUnsupported, fmt.Sprintf(format, a...))
}

// egress maps a session's egress settings onto Modal's allowlists. It never
// widens: a setting Modal cannot enforce at least as strictly as the agent
// is refused with runtime.ErrUnsupported.
func (d *Driver) egress(e *contract.Egress) (Egress, error) {
	if d.cfg.BlockEgress {
		// Only the control plane: the agent's callbacks still work, pages reach nothing.
		return Egress{Domains: []string{d.controlHost}}, nil
	}
	if e == nil {
		return Egress{CIDRs: d.cfg.EgressCIDRs}, nil
	}
	if len(e.Allow) > 0 {
		if err := CheckPublic(e.Allow); err != nil {
			return Egress{}, unsupported("OPENBASE_EGRESS_ALLOW: %v", err)
		}
	}
	var hosts []string
	for _, r := range e.Routes {
		if r.Server == "" {
			continue
		}
		u, err := url.Parse(r.Server)
		if err != nil || u.Hostname() == "" {
			return Egress{}, unsupported("proxy %q has no host", redact(r.Server))
		}
		h := strings.ToLower(u.Hostname())
		if ip, err := netip.ParseAddr(h); err == nil {
			if denied(ip) {
				return Egress{}, unsupported("proxy %s is on a private or special address, which Modal sandboxes cannot reach", h)
			}
			if len(e.AllowedDomains) > 0 {
				return Egress{}, unsupported("proxy %s is an IP address, which a domain allowlist cannot name", h)
			}
		}
		hosts = append(hosts, h)
	}
	if len(e.AllowedDomains) == 0 {
		return Egress{CIDRs: d.cfg.EgressCIDRs}, nil
	}
	if len(e.Allow) > 0 {
		return Egress{}, unsupported("allowedDomains cannot be combined with OPENBASE_EGRESS_ALLOW ranges")
	}
	out := []string{d.controlHost}
	for _, dom := range e.AllowedDomains {
		dom = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(dom), "."))
		if net.ParseIP(dom) != nil || dom == "" || strings.ContainsAny(dom, "*/: ") {
			return Egress{}, unsupported("allowed domain %q cannot be enforced as a Modal domain allowlist", dom)
		}
		out = append(out, dom, "*."+dom)
	}
	out = append(out, hosts...)
	slices.Sort(out)
	return Egress{Domains: slices.Compact(out)}, nil
}

func denied(ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, p := range netguard.Ranges {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func redact(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return "(unparsable)"
	}
	u.User = nil
	return u.String()
}
