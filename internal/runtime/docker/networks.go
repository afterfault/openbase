// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"context"
	"net/netip"
	"strings"
	"time"

	"github.com/moby/moby/api/types/system"
	"github.com/moby/moby/client"

	"github.com/afterfault/openbase/internal/runtime"
)

// dockerDefaultPools are the address pools of a Docker daemon whose
// daemon.json sets no default-address-pools (Docker's documented defaults):
// 172.17.0.0/16 to 172.31.0.0/16, one network each, and 192.168.0.0/16 in
// /20s; 31 networks.
var dockerDefaultPools = func() []system.NetworkAddressPool {
	var out []system.NetworkAddressPool
	for b := 17; b <= 31; b++ {
		out = append(out, system.NetworkAddressPool{Base: netip.PrefixFrom(netip.AddrFrom4([4]byte{172, byte(b), 0, 0}), 16), Size: 16})
	}
	return append(out, system.NetworkAddressPool{Base: netip.MustParsePrefix("192.168.0.0/16"), Size: 20})
}()

// maxPoolBits bounds the networks counted per pool to 1<<maxPoolBits: far
// more than any host runs sessions, and a pool such as 10.0.0.0/8 in /30s
// does not overflow the count.
const maxPoolBits = 16

// SessionNetworks counts the networks the daemon's address pools can still
// give sandboxes, each of which gets one of its own: those no other network
// holds. This installation's session networks count as free, since the
// sandboxes on them are sessions. With OPENBASE_SESSION_NETWORKS=shared
// there is no such bound.
func (d *Driver) SessionNetworks(ctx context.Context) (runtime.Networks, error) {
	if d.cfg.SharedSessionNetwork {
		return runtime.Networks{Free: -1}, nil
	}
	info, err := d.c.Info(ctx, client.InfoOptions{})
	if err != nil {
		return runtime.Networks{}, err
	}
	pools := info.Info.DefaultAddressPools
	assumed := len(pools) == 0
	if assumed {
		pools = dockerDefaultPools
	}
	r, err := d.c.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return runtime.Networks{}, err
	}
	var taken []netip.Prefix
	for _, n := range r.Items {
		if n.Name != d.cfg.SessionNetwork && d.ours(n.Labels) {
			continue
		}
		for _, c := range n.IPAM.Config {
			taken = append(taken, c.Subnet)
		}
	}
	return runtime.Networks{Free: freeNetworks(pools, taken), Assumed: assumed}, nil
}

// freeNetworks is how many IPv4 networks the pools split into that no
// taken subnet overlaps.
func freeNetworks(pools []system.NetworkAddressPool, taken []netip.Prefix) int {
	free := 0
	for _, p := range pools {
		base := p.Base.Masked()
		if !base.IsValid() || !base.Addr().Is4() || p.Size < base.Bits() || p.Size > 32 {
			continue
		}
		total := 1 << min(p.Size-base.Bits(), maxPoolBits)
		used := map[netip.Prefix]bool{}
		wide := 0
		for _, t := range taken {
			t = t.Masked()
			if !t.IsValid() || !t.Addr().Is4() || !t.Overlaps(base) {
				continue
			}
			if t.Bits() >= p.Size {
				used[netip.PrefixFrom(t.Addr(), p.Size).Masked()] = true
			} else {
				// A subnet wider than one network takes every network it
				// covers inside the pool.
				wide += 1 << min(p.Size-max(t.Bits(), base.Bits()), maxPoolBits)
			}
		}
		free += max(total-len(used)-wide, 0)
	}
	return free
}

// poolsExhausted reports whether a network create failed for want of an
// address pool.
func poolsExhausted(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "non-overlapping") || strings.Contains(err.Error(), "address pool"))
}

// networkWait is how long a network create that found the address pools
// full waits for this process's own session-network removals to free one.
const networkWait = 15 * time.Second

// createWaitingForDrops runs create and, while it fails for want of an
// address pool and this process is removing session networks (a session
// that just ended), tries again as they finish.
func (d *Driver) createWaitingForDrops(ctx context.Context, create func() error) error {
	err := create()
	deadline := time.Now().Add(networkWait)
	for poolsExhausted(err) && d.dropping.Load() > 0 && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return err
		case <-time.After(200 * time.Millisecond):
		}
		err = create()
	}
	return err
}
