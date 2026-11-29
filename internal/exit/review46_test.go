// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package exit

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
)

// Review of PR #46: the router's WAN address is only refused when it is
// the one address the control plane happened to see. On a dual-stack home
// the control plane sees the exit's IPv6 address (or, behind a reverse
// proxy, the proxy's address), so the router's public IPv4 is not known and
// a session can connect to it (hairpin NAT reaches the router's admin page).
// The exit now asks the control plane for its address over IPv4 and over
// IPv6 (learnPublic); the answers here are what a control plane behind a
// trusted proxy returns.
func TestReview46RouterIPv4UnknownOnDualStack(t *testing.T) {
	g, err := newGuard(nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &client{guard: g, opts: ClientOptions{Whoami: func(_ context.Context, network string) (string, error) {
		if network == "tcp4" {
			return "81.2.69.160", nil
		}
		return "2a02:c7c:1:2::10", nil
	}}}
	g.ifaces = func() ([]net.Addr, error) {
		_, lan, _ := net.ParseCIDR("192.168.1.20/24")
		lan.IP = net.ParseIP("192.168.1.20")
		_, v6, _ := net.ParseCIDR("2a02:c7c:1:2::10/64")
		v6.IP = net.ParseIP("2a02:c7c:1:2::10")
		return []net.Addr{lan, v6}, nil
	}
	// The exit connected to the control plane over IPv6: ready carries that.
	g.setPublic("2a02:c7c:1:2::10")
	c.learnPublic(t.Context())
	// 81.2.69.160 is the home's public IPv4 (the router's WAN address), as
	// any IPv4-only "what is my IP" page reached through the exit shows.
	if g.denied(netip.MustParseAddr("81.2.69.160")) == "" {
		t.Error("the router's public IPv4 is reachable through the exit")
	}
	// Behind a reverse proxy the exit is told the proxy's address instead.
	g.setPublic("10.0.0.7")
	if g.denied(netip.MustParseAddr("81.2.69.160")) == "" {
		t.Error("behind a reverse proxy the router's public IPv4 is reachable through the exit")
	}
	// A later round that cannot reach the control plane over IPv4 keeps the
	// address it learned.
	c.opts.Whoami = func(context.Context, string) (string, error) { return "", errors.New("unreachable") }
	c.learnPublic(t.Context())
	if g.denied(netip.MustParseAddr("81.2.69.160")) == "" {
		t.Error("a failed refresh forgot the router's public IPv4")
	}
	// The home's IPv6 block around a learned IPv6 address is refused too.
	if g.denied(netip.MustParseAddr("2a02:c7c:1:7::1")) == "" {
		t.Error("the home's delegated IPv6 block is reachable through the exit")
	}
}

// Review of PR #46: the exit's own IPv6 network is taken from interface
// masks. A DHCPv6 (or NetworkManager) address is reported as a /128, so the
// rest of the home /64 is reachable; every config leaves sibling /64s of the
// delegated prefix (guest or IoT networks) reachable.
func TestReview46OwnIPv6NetworkFromMask(t *testing.T) {
	g, err := newGuard(nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	g.ifaces = func() ([]net.Addr, error) {
		_, v6, _ := net.ParseCIDR("2a02:c7c:1:2::10/128")
		v6.IP = net.ParseIP("2a02:c7c:1:2::10")
		return []net.Addr{v6}, nil
	}
	for _, s := range []string{
		"2a02:c7c:1:2::1",   // the router's LAN address on the same /64
		"2a02:c7c:1:2::abc", // a NAS on the same /64
		"2a02:c7c:1:3::5",   // a camera on the IoT /64 of the same /56
	} {
		if g.denied(netip.MustParseAddr(s)) == "" {
			t.Errorf("%s (the home network) is reachable through the exit", s)
		}
	}
}

// The home block comes from a /64 interface too, and its size is the
// configured one.
func TestReview46HomeIPv6Block(t *testing.T) {
	for _, tc := range []struct {
		iface  string
		bits   int
		denied []string
		open   []string
	}{
		{"2a02:c7c:1:2::10/64", 0, []string{"2a02:c7c:1:2::1", "2a02:c7c:1:ff::1"}, []string{"2a02:c7c:1:100::1", "2a02:c7c:2::1"}},
		{"2a02:c7c:1:2::10/128", 0, []string{"2a02:c7c:1:2::1", "2a02:c7c:1:ff::1"}, []string{"2a02:c7c:1:100::1"}},
		{"2a02:c7c:1:2::10/128", 48, []string{"2a02:c7c:1:ffff::1"}, []string{"2a02:c7c:2::1"}},
		{"2a02:c7c:1:2::10/128", 64, []string{"2a02:c7c:1:2::1"}, []string{"2a02:c7c:1:3::5"}},
	} {
		g, err := newGuard(nil, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.bits != 0 {
			g.v6Home = tc.bits
		}
		p := netip.MustParsePrefix(tc.iface)
		g.ifaces = func() ([]net.Addr, error) {
			return []net.Addr{&net.IPNet{IP: net.IP(p.Addr().AsSlice()), Mask: net.CIDRMask(p.Bits(), 128)}}, nil
		}
		for _, s := range tc.denied {
			if g.denied(netip.MustParseAddr(s)) == "" {
				t.Errorf("%s /%d: %s is reachable", tc.iface, tc.bits, s)
			}
		}
		for _, s := range tc.open {
			if r := g.denied(netip.MustParseAddr(s)); r != "" {
				t.Errorf("%s /%d: %s refused (%s)", tc.iface, tc.bits, s, r)
			}
		}
	}
}
