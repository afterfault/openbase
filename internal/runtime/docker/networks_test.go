// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"errors"
	"net/netip"
	"testing"

	"github.com/moby/moby/api/types/system"
)

func prefixes(s ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(s))
	for i, p := range s {
		out[i] = netip.MustParsePrefix(p)
	}
	return out
}

// The networks a daemon can still give sandboxes: its pools split into
// networks, less those other networks hold. A stock daemon has 31.
func TestFreeNetworks(t *testing.T) {
	raised := []system.NetworkAddressPool{{Base: netip.MustParsePrefix("10.200.0.0/16"), Size: 24}}
	for _, c := range []struct {
		name  string
		pools []system.NetworkAddressPool
		taken []netip.Prefix
		want  int
	}{
		{"stock daemon, nothing else", dockerDefaultPools, nil, 31},
		// docker0, the compose network and the installation's session
		// network: what a Compose stack holds before any session.
		{"stock daemon, a stack", dockerDefaultPools, prefixes("172.17.0.0/16", "172.18.0.0/16", "172.19.0.0/16"), 28},
		{"stock daemon, /20s from the 192.168 pool", dockerDefaultPools, prefixes("172.17.0.0/16", "192.168.0.0/20", "192.168.16.0/20"), 28},
		// One network set by hand inside a pool network takes that network.
		{"a /24 inside a /16 network", dockerDefaultPools, prefixes("172.20.5.0/24", "172.20.9.0/24"), 30},
		// A wide subnet takes every network it covers.
		{"a /12 over the 172 pools", dockerDefaultPools, prefixes("172.16.0.0/12"), 16},
		{"raised pools", raised, prefixes("172.17.0.0/16", "10.200.0.0/24"), 255},
		{"a /8 over the pool, and ipv6", raised, prefixes("10.0.0.0/8", "fd00::/64"), 0},
		{"outside every pool", raised, prefixes("192.0.2.0/24", "10.201.0.0/16"), 256},
		{"ipv6 pools are not counted", []system.NetworkAddressPool{{Base: netip.MustParsePrefix("fd00::/48"), Size: 64}}, nil, 0},
		{"size above /32", []system.NetworkAddressPool{{Base: netip.MustParsePrefix("10.0.0.0/24"), Size: 33}}, nil, 0},
		{"size below the base", []system.NetworkAddressPool{{Base: netip.MustParsePrefix("10.0.0.0/24"), Size: 16}}, nil, 0},
		{"zero pool", []system.NetworkAddressPool{{}}, nil, 0},
		{"huge pool is capped", []system.NetworkAddressPool{{Base: netip.MustParsePrefix("0.0.0.0/0"), Size: 32}}, nil, 1 << 16},
		{"invalid subnets ignored", raised, []netip.Prefix{{}, netip.MustParsePrefix("10.200.3.0/24")}, 255},
		{"more taken than the pool holds", []system.NetworkAddressPool{{Base: netip.MustParsePrefix("10.1.0.0/23"), Size: 24}}, prefixes("10.0.0.0/8", "10.1.0.0/16"), 0},
	} {
		if got := freeNetworks(c.pools, c.taken); got != c.want {
			t.Errorf("%s: %d free networks, want %d", c.name, got, c.want)
		}
	}
}

func TestPoolsExhausted(t *testing.T) {
	for err, want := range map[error]bool{
		nil: false,
		errors.New("Error response from daemon: could not find an available, non-overlapping IPv4 address pool among the defaults to assign to the network"): true,
		errors.New("all predefined address pools have been fully subnetted"):                                                                                 true,
		errors.New("network with name x already exists"):                                                                                                     false,
	} {
		if got := poolsExhausted(err); got != want {
			t.Errorf("poolsExhausted(%v) = %v", err, got)
		}
	}
}
