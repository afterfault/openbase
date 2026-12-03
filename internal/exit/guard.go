// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package exit

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/afterfault/openbase/internal/netguard"
)

// Refusal reasons an exit sends back with a stream it will not carry. The
// control plane passes them to the session as the error's text.
const (
	reasonPort        = "port"
	reasonPrivate     = "private_network"
	reasonResolve     = "resolve"
	reasonUnreachable = "unreachable"
	reasonPaused      = "paused"
	reasonCap         = "cap"
	reasonInvalid     = "invalid"
	reasonStarting    = "starting"
)

// errRefused carries a refusal reason.
type errRefused struct{ reason, detail string }

func (e errRefused) Error() string {
	if e.detail == "" {
		return e.reason
	}
	return e.reason + ": " + e.detail
}

// DefaultPorts are the destination ports an exit carries unless told
// otherwise: the web.
var DefaultPorts = []int{80, 443}

// DefaultIPv6HomePrefix is the length of the IPv6 block an exit treats as
// its own home network: a home is usually delegated a /56 (some ISPs give a
// /48 or a /60), split into /64s for the LAN, the guest and the IoT networks.
const DefaultIPv6HomePrefix = 56

// guard decides which destinations the exit's machine connects to. It never
// reaches private, LAN, link-local, loopback or metadata addresses, nor any
// address of the machine's own interfaces or their subnets, nor its home's
// whole delegated IPv6 block, nor the home's own public addresses (a home
// router's WAN address, which hairpin NAT turns into its admin page and its
// port forwards): the one the control plane saw the exit connect from, and
// the IPv4 and IPv6 ones the exit asks the control plane for separately
// (learnPublic). Names are resolved here and every answer is checked: a name
// with any refused answer is refused whole, and the connection goes to a
// checked address, which the dialer's Control hook checks once more at
// connect time, so DNS rebinding cannot slip a private address in between.
type guard struct {
	ports  map[int]bool
	allow  []netip.Prefix // tests only: ranges reachable despite the rules
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	local  net.Addr // tests only: source address of outgoing connections
	// dialAddr, when set, replaces the dialer (tests only).
	dialAddr func(ctx context.Context, address string) (net.Conn, error)
	ifaces   func() ([]net.Addr, error)

	// v6Home is the length of the IPv6 block around each of the machine's
	// global IPv6 addresses that is refused as the home network.
	v6Home int

	mu      sync.Mutex
	public  map[string]netip.Addr // by source: "control", "tcp4", "tcp6"
	own     []netip.Prefix
	ownAt   time.Time
	ownLife time.Duration
}

func newGuard(ports []int, allow []netip.Prefix, lookup func(context.Context, string) ([]netip.Addr, error), local net.Addr) (*guard, error) {
	if len(ports) == 0 {
		ports = DefaultPorts
	}
	g := &guard{ports: map[int]bool{}, allow: allow, lookup: lookup, local: local, ifaces: net.InterfaceAddrs, ownLife: 30 * time.Second,
		v6Home: DefaultIPv6HomePrefix, public: map[string]netip.Addr{}}
	for _, p := range ports {
		if p < 1 || p > 65535 {
			return nil, fmt.Errorf("exit: port %d is not a TCP port", p)
		}
		g.ports[p] = true
	}
	if g.lookup == nil {
		g.lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	return g, nil
}

// setPublic records the address the control plane saw this exit connect from.
func (g *guard) setPublic(s string) { g.learned("control", s) }

// learned records one of the home's public addresses, by where it was
// learned: "control" (the control channel's address) or the network the
// exit asked over ("tcp4", "tcp6"). A newer answer from the same source
// replaces the older one.
func (g *guard) learned(source, s string) {
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return
	}
	g.mu.Lock()
	g.public[source] = ip.Unmap()
	g.mu.Unlock()
}

// homeBlocks returns the prefixes refused around an own global IPv6
// address: its /64 (the LAN it is on, whatever the interface mask says: a
// DHCPv6 address is reported as a /128) and the home's delegated block (the
// sibling /64s of the guest and IoT networks).
func (g *guard) homeBlocks(ip netip.Addr) []netip.Prefix {
	if !ip.Is6() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return nil
	}
	var out []netip.Prefix
	for _, bits := range []int{64, g.v6Home} {
		if bits > 0 && bits <= 64 {
			if p, err := ip.Prefix(bits); err == nil {
				out = append(out, p)
			}
		}
	}
	return out
}

// ownPrefixes returns the machine's interface subnets, refreshed now and
// then, so a network change (another Wi-Fi, a VPN) is picked up.
func (g *guard) ownPrefixes() []netip.Prefix {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.own != nil && time.Since(g.ownAt) < g.ownLife {
		return g.own
	}
	own := []netip.Prefix{}
	if addrs, err := g.ifaces(); err == nil {
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(n.IP)
			if !ok {
				continue
			}
			ip = ip.Unmap()
			bits, _ := n.Mask.Size()
			if ip.Is4() && bits > 32 {
				bits -= 96
			}
			if p, err := ip.Prefix(bits); err == nil {
				own = append(own, p)
			}
			own = append(own, netip.PrefixFrom(ip, ip.BitLen()))
			own = append(own, g.homeBlocks(ip)...)
		}
	}
	g.own, g.ownAt = own, time.Now()
	return own
}

// denied reports why ip may not be reached, or "".
func (g *guard) denied(ip netip.Addr) string {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.Zone() != "" {
		return reasonPrivate
	}
	for _, p := range g.allow {
		if p.Contains(ip) {
			return ""
		}
	}
	for _, p := range netguard.Ranges {
		if p.Contains(ip) {
			return reasonPrivate
		}
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return reasonPrivate
	}
	for _, p := range g.ownPrefixes() {
		if p.Contains(ip) {
			return reasonPrivate
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, public := range g.public {
		if public == ip {
			return reasonPrivate
		}
		for _, p := range g.homeBlocks(public) {
			if p.Contains(ip) {
				return reasonPrivate
			}
		}
	}
	return ""
}

// resolve checks target (host:port) and returns the addresses to dial.
func (g *guard) resolve(ctx context.Context, target string) ([]netip.AddrPort, error) {
	host, rawPort, err := net.SplitHostPort(target)
	if err != nil || host == "" || len(host) > 253 {
		return nil, errRefused{reason: reasonInvalid}
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != rawPort {
		return nil, errRefused{reason: reasonInvalid}
	}
	if !g.ports[port] {
		return nil, errRefused{reason: reasonPort, detail: "this exit carries only ports " + g.portList()}
	}
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else {
		lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		ips, err = g.lookup(lctx, host)
		cancel()
		if err != nil || len(ips) == 0 {
			return nil, errRefused{reason: reasonResolve, detail: "the name did not resolve on the exit's network"}
		}
	}
	out := make([]netip.AddrPort, 0, len(ips))
	for _, ip := range ips {
		if r := g.denied(ip); r != "" {
			// One private answer refuses the whole name: a rebinding name
			// mixes a public answer with a private one.
			return nil, errRefused{reason: r, detail: "the destination is a private, local or reserved address"}
		}
		out = append(out, netip.AddrPortFrom(ip.Unmap(), uint16(port))) // #nosec G115 -- checked above
	}
	return out, nil
}

func (g *guard) portList() string {
	s := ""
	for p := 1; p <= 65535; p++ {
		if g.ports[p] {
			if s != "" {
				s += ", "
			}
			s += strconv.Itoa(p)
		}
	}
	return s
}

// control checks the address the socket is about to connect to, after any
// resolution: the last word on where the connection goes.
func (g *guard) control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || g.denied(ap.Addr()) != "" {
		return errRefused{reason: reasonPrivate}
	}
	return nil
}

// dial connects to target through the guard.
func (g *guard) dial(ctx context.Context, target string) (net.Conn, error) {
	addrs, err := g.resolve(ctx, target)
	if err != nil {
		return nil, err
	}
	addrs = interleave(addrs)
	dial := g.dialAddr
	if dial == nil {
		d := net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second, LocalAddr: g.local, Control: g.control}
		dial = func(ctx context.Context, a string) (net.Conn, error) { return d.DialContext(ctx, "tcp", a) }
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		c   net.Conn
		err error
	}
	results := make(chan result, len(addrs))
	next, pending := 0, 0
	start := func() {
		a := addrs[next].String()
		next++
		pending++
		go func() {
			c, err := dial(ctx, a)
			results <- result{c, err}
		}()
	}
	// drain closes what the attempts still running connect, once the dial
	// has its answer.
	drain := func(n int) {
		go func() {
			for ; n > 0; n-- {
				if r := <-results; r.c != nil {
					_ = r.c.Close()
				}
			}
		}()
	}
	var last error = errRefused{reason: reasonUnreachable}
	for {
		if pending == 0 {
			if next == len(addrs) {
				return nil, last
			}
			start()
		}
		var stagger <-chan time.Time
		if next < len(addrs) {
			stagger = time.After(dialStagger)
		}
		select {
		case r := <-results:
			pending--
			if r.err == nil {
				cancel()
				drain(pending)
				return r.c, nil
			}
			var rf errRefused
			if errors.As(r.err, &rf) {
				cancel()
				drain(pending)
				return nil, rf
			}
			last = errRefused{reason: reasonUnreachable, detail: "the destination did not accept the connection"}
			if next < len(addrs) {
				start()
			}
		case <-stagger:
			start()
		}
	}
}

// dialStagger is how long dial waits on one address before it also tries
// the next (RFC 8305 suggests 250 ms).
const dialStagger = 250 * time.Millisecond

// interleave orders addresses for dial: IPv6 and IPv4 alternate, starting
// with the family of the first answer, each family in the order resolved.
// A home with no route for one family (IPv4-only, which is common) then
// loses a quarter second to it, not a dial timeout for every address of it.
func interleave(addrs []netip.AddrPort) []netip.AddrPort {
	var v4, v6 []netip.AddrPort
	for _, a := range addrs {
		if a.Addr().Is4() {
			v4 = append(v4, a)
		} else {
			v6 = append(v6, a)
		}
	}
	first, second := v6, v4
	if len(addrs) > 0 && addrs[0].Addr().Is4() {
		first, second = v4, v6
	}
	out := make([]netip.AddrPort, 0, len(addrs))
	for i := 0; i < len(first) || i < len(second); i++ {
		if i < len(first) {
			out = append(out, first[i])
		}
		if i < len(second) {
			out = append(out, second[i])
		}
	}
	return out
}
