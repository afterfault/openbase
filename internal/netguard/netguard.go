// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package netguard decides which addresses server-side requests may reach.
//
// Fetch, webhook deliveries and the session egress proxy all refuse loopback,
// private, link-local (cloud metadata included), carrier-grade NAT and other
// special ranges unless the operator allows them with OPENBASE_EGRESS_ALLOW.
// The dialer resolves names itself and connects only to the checked address,
// so DNS rebinding cannot slip a denied address in after the check.
package netguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"time"
)

// ErrDenied means the destination is in a range that may not be reached.
var ErrDenied = errors.New("destination address is not allowed")

// Ranges are denied unless allowed: loopback, private, link-local (including
// cloud metadata), carrier-grade NAT, benchmarking, documentation, multicast,
// NAT64, IPv4-compatible IPv6 (::/96), 6to4 (2002::/16) and Teredo
// (2001::/32), the last three because they embed an IPv4 address that may be
// private.
var Ranges = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3",
		"::/96", "::/127", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/32", "2001:db8::/32", "2002::/16", "fc00::/7", "fe80::/10", "ff00::/8"} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// Guard checks and dials addresses against the deny list and an allow list.
type Guard struct {
	allow  []netip.Prefix
	dialer net.Dialer
	// Lookup resolves host names; tests replace it.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
}

// New parses the operator's allowed CIDR ranges.
func New(allow []string) (*Guard, error) {
	g := &Guard{dialer: net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}}
	g.Lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}
	for _, s := range allow {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, errors.New("invalid allowed range " + s)
		}
		g.allow = append(g.allow, p.Masked())
	}
	return g, nil
}

// Denied reports whether ip may not be reached.
func (g *Guard) Denied(ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, p := range g.allow {
		if p.Contains(ip) {
			return false
		}
	}
	for _, p := range Ranges {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// Resolve returns the allowed addresses of host, or ErrDenied when there are none.
func (g *Guard) Resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else if ips, err = g.Lookup(ctx, host); err != nil {
		return nil, err
	}
	var ok []netip.Addr
	for _, ip := range ips {
		if !g.Denied(ip) {
			ok = append(ok, ip.Unmap())
		}
	}
	if len(ok) == 0 {
		return nil, ErrDenied
	}
	return ok, nil
}

// DialContext is a net.Dialer-compatible dial that connects only to allowed addresses.
func (g *Guard) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := g.Resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	var last error
	for _, ip := range ips {
		c, err := g.dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, last
}
