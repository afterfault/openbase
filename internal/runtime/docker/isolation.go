// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/netguard"
)

// Session isolation on Docker (docs/security-model.md). Every sandbox runs on
// a bridge network of its own, SessionNetwork-<identity>, which only the
// control plane joins, so no sandbox can address another. A firewall loaded
// into the sandbox's network namespace before its browser starts admits
// connections to the agent only from the control plane and refuses the
// sandbox's own connections to private, link-local (cloud metadata) and other
// special ranges and to the host's addresses, except the control plane's
// internal port and what OPENBASE_EGRESS_ALLOW opens. When what it opens is
// on the installation network itself, the sandbox is attached to that network
// too (joinInstallation), behind the same firewall.

// sessionNetLabel names, on a sandbox, the network it runs on.
const sessionNetLabel = "openbase.session_network"

// hostAddressesLabel marks the short-lived container that lists the host's
// addresses.
const hostAddressesLabel = "openbase.host_addresses"

// orphanNetworkAge is how old a session network without a sandbox must be
// before the sweep removes it: Start creates it just before the container.
const orphanNetworkAge = 2 * time.Minute

// hostAddressTTL is how long the host's addresses are reused.
const hostAddressTTL = 10 * time.Minute

var containerIDPattern = regexp.MustCompile(`/containers/([0-9a-f]{64})/(?:hostname|hosts|resolv\.conf)`)

// isolation is the driver's view of where the control plane runs.
type isolation struct {
	mu      sync.Mutex
	located bool
	// self is the control plane's container when it has a network namespace
	// of its own (Docker Compose); "" when it runs in the host's, where every
	// bridge's gateway is one of its addresses.
	self string
	// internal is OPENBASE_INTERNAL_URL, the address sandboxes call back on.
	internal string

	hostMu sync.Mutex
	host   []netip.Addr
	hostAt time.Time

	joined sync.Map // session network name -> struct{}

	instMu       sync.Mutex
	instRead     bool
	instSubnets  []netip.Prefix
	instGateways []netip.Addr
}

// SetInternalURL records the address sandboxes call the control plane on, so
// the control plane can take that name on every session network it joins.
func (d *Driver) SetInternalURL(u string) {
	d.iso.mu.Lock()
	d.iso.internal = u
	d.iso.mu.Unlock()
}

func (d *Driver) internalURL(fallback string) string {
	d.iso.mu.Lock()
	defer d.iso.mu.Unlock()
	if d.iso.internal == "" {
		d.iso.internal = fallback
	}
	return d.iso.internal
}

// locate finds the control plane's own container, once.
func (d *Driver) locate(ctx context.Context) (string, error) {
	d.iso.mu.Lock()
	defer d.iso.mu.Unlock()
	if d.iso.located {
		return d.iso.self, nil
	}
	var candidates []string
	if b, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		if m := containerIDPattern.FindSubmatch(b); m != nil {
			candidates = append(candidates, string(m[1]))
		}
	}
	if h, err := os.Hostname(); err == nil && len(h) >= 12 && isHex(h) {
		candidates = append(candidates, h)
	}
	for _, id := range candidates {
		r, err := d.c.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if errdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		c := r.Container
		if !strings.HasPrefix(c.ID, id) {
			continue
		}
		if c.HostConfig == nil || !c.HostConfig.NetworkMode.IsHost() {
			d.iso.self = c.ID
		}
		break
	}
	d.iso.located = true
	return d.iso.self, nil
}

func isHex(s string) bool {
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// controlHost is the host part of the internal URL, and whether it is an
// address rather than a name.
func controlHost(internal string) (host string, port uint16, ip netip.Addr, err error) {
	u, err := url.Parse(internal)
	if err != nil || u.Hostname() == "" {
		return "", 0, netip.Addr{}, fmt.Errorf("invalid control plane URL %q", internal)
	}
	p := u.Port()
	if p == "" {
		p = "80"
		if u.Scheme == "https" {
			p = "443"
		}
	}
	n, err := strconv.ParseUint(p, 10, 16)
	if err != nil {
		return "", 0, netip.Addr{}, fmt.Errorf("invalid control plane port %q", p)
	}
	ip, _ = netip.ParseAddr(u.Hostname())
	return u.Hostname(), uint16(n), ip, nil
}

// sessionNetworkName is the network a sandbox with this identity runs on.
func (d *Driver) sessionNetworkName(identity string) string {
	if d.cfg.SharedSessionNetwork {
		return d.cfg.SessionNetwork
	}
	return d.cfg.SessionNetwork + "-" + identity
}

// ours reports whether a network is one of this installation's session
// networks.
func (d *Driver) ours(labels map[string]string) bool {
	return labels[managed] == "true" && labels[networkLabel] == d.cfg.SessionNetwork
}

// prepareNetwork creates a sandbox's own network and joins the control
// plane to it. The shared network (OPENBASE_SESSION_NETWORKS=shared) already
// exists.
func (d *Driver) prepareNetwork(ctx context.Context, name, control string) error {
	if name == d.cfg.SessionNetwork {
		return nil
	}
	self, err := d.locate(ctx)
	if err != nil {
		return err
	}
	host, _, ip, err := controlHost(control)
	if err != nil {
		return err
	}
	if self != "" && ip.IsValid() {
		return fmt.Errorf("OPENBASE_INTERNAL_URL must name the control plane by DNS name (it is %s) when the control plane runs in a container with per-session networks; or set OPENBASE_SESSION_NETWORKS=shared", host)
	}
	// Right after a burst of sessions ends, their networks may still be
	// going: wait for those before giving up on the address pools.
	err = d.createWaitingForDrops(ctx, func() error {
		_, err := d.c.NetworkCreate(ctx, name, client.NetworkCreateOptions{
			Driver: "bridge", EnableIPv6: new(false),
			Labels: map[string]string{managed: "true", networkLabel: d.cfg.SessionNetwork},
		})
		return err
	})
	if err != nil && !errdefs.IsConflict(err) {
		if poolsExhausted(err) {
			return fmt.Errorf("create session network: %w (the Docker daemon has no address pool left; raise default-address-pools in daemon.json, or set OPENBASE_SESSION_NETWORKS=shared)", err)
		}
		return fmt.Errorf("create session network: %w", err)
	}
	if err != nil {
		n, ierr := d.c.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
		if ierr != nil {
			return ierr
		}
		if !d.ours(n.Network.Labels) {
			return fmt.Errorf("network %s exists and is not an OpenBase session network", name)
		}
	}
	if self == "" {
		return nil
	}
	return d.join(ctx, name, self, host)
}

// join connects the control plane's container to a session network, under
// the name sandboxes call it by.
func (d *Driver) join(ctx context.Context, name, self, alias string) error {
	if _, ok := d.iso.joined.Load(name); ok {
		return nil
	}
	var aliases []string
	if _, err := netip.ParseAddr(alias); err != nil && alias != "" {
		aliases = []string{alias}
	}
	_, err := d.c.NetworkConnect(ctx, name, client.NetworkConnectOptions{Container: self, EndpointConfig: &network.EndpointSettings{Aliases: aliases}})
	if err != nil && !strings.Contains(err.Error(), "already exists") {
		return fmt.Errorf("join session network: %w", err)
	}
	d.iso.joined.Store(name, struct{}{})
	return nil
}

// joinIfOurs joins a network another replica created, when it is one of
// this installation's session networks.
func (d *Driver) joinIfOurs(ctx context.Context, name string) error {
	self, err := d.locate(ctx)
	if err != nil || self == "" {
		return err
	}
	if _, ok := d.iso.joined.Load(name); ok {
		return nil
	}
	n, err := d.c.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !d.ours(n.Network.Labels) {
		return nil
	}
	if _, ok := n.Network.Containers[self]; ok {
		d.iso.joined.Store(name, struct{}{})
		return nil
	}
	internal := d.internalURL("")
	if internal == "" {
		return nil
	}
	host, _, _, err := controlHost(internal)
	if err != nil {
		return err
	}
	return d.join(ctx, name, self, host)
}

// dropNetwork removes a sandbox's own network once the sandbox is gone,
// disconnecting the control plane replicas first.
func (d *Driver) dropNetwork(ctx context.Context, name string) error {
	if name == "" || name == d.cfg.SessionNetwork {
		return nil
	}
	n, err := d.c.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if errdefs.IsNotFound(err) {
		d.iso.joined.Delete(name)
		return nil
	}
	if err != nil {
		return err
	}
	if !d.ours(n.Network.Labels) {
		return nil
	}
	for id := range n.Network.Containers {
		if _, err := d.c.NetworkDisconnect(ctx, name, client.NetworkDisconnectOptions{Container: id, Force: true}); err != nil && !errdefs.IsNotFound(err) {
			return fmt.Errorf("leave session network: %w", err)
		}
	}
	if _, err := d.c.NetworkRemove(ctx, name, client.NetworkRemoveOptions{}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove session network: %w", err)
	}
	d.iso.joined.Delete(name)
	return nil
}

// sweepNetworks removes session networks whose sandbox is gone (a crash
// between the two removals) and joins the ones other replicas created.
func (d *Driver) sweepNetworks(ctx context.Context, live map[string]bool) error {
	r, err := d.c.NetworkList(ctx, client.NetworkListOptions{Filters: make(client.Filters).Add("label", managed+"=true").Add("label", networkLabel+"="+d.cfg.SessionNetwork)})
	if err != nil {
		return err
	}
	var errs []error
	for _, n := range r.Items {
		if n.Name == d.cfg.SessionNetwork || !strings.HasPrefix(n.Name, d.cfg.SessionNetwork+"-") {
			continue
		}
		if live[n.Name] {
			errs = append(errs, d.joinIfOurs(ctx, n.Name))
			continue
		}
		if time.Since(n.Created) < orphanNetworkAge {
			continue
		}
		errs = append(errs, d.dropNetwork(ctx, n.Name))
	}
	return errors.Join(errs...)
}

// firewall is the ruleset loaded into a sandbox's network namespace.
type firewall struct {
	// agentFrom may open connections to the agent (the control plane).
	agentFrom []netip.Prefix
	// refuseFirst are refused before anything else is allowed: the bridge
	// gateway when the control plane is not the host.
	refuseFirst []netip.Addr
	// controlTo are the control plane's addresses, reachable on controlPort.
	controlTo   []netip.Prefix
	controlPort uint16
	// host are the host's own addresses, refused unless allowed.
	host []netip.Addr
	// allow are the operator's OPENBASE_EGRESS_ALLOW ranges and proxy pool.
	allow []netip.Prefix
	// dns are non-loopback IPv4 resolvers from the sandbox's /etc/resolv.conf
	// when its network has no Docker embedded resolver (the default bridge).
	dns []netip.Addr
}

// verdict is what a firewall rule does with the packets it matches.
type verdict int

const (
	accept verdict = iota
	// reset refuses a TCP connection with a reset.
	reset
	// prohibit refuses with ICMP "administratively prohibited".
	prohibit
)

// rule is one rule of the firewall. Both forms of the firewall, the
// iptables-restore input (rules) and the nftables ruleset (nftables), are
// rendered from the same list, so they cannot hold different policies.
type rule struct {
	output bool // the OUTPUT chain; INPUT otherwise
	lo     bool // the loopback interface only
	// tracked matches packets of established or related connections only.
	tracked  bool
	src, dst netip.Prefix
	proto    string // "tcp", "udp" or "" (any)
	dport    uint16
	// root matches packets of sockets owned by uid 0 only: the iptables owner
	// match, or nftables' meta skuid.
	root    bool
	verdict verdict
}

// table is one address family's filter table. Its INPUT and FORWARD chains
// drop what no rule accepts; OUTPUT does too unless outputAccept is set.
type table struct {
	outputAccept bool
	rules        []rule
}

// tables is the policy, for IPv4 and IPv6. Sandboxes use IPv4 only, so IPv6
// admits nothing but loopback.
func (f firewall) tables() (v4, v6 table) {
	add := func(r rule) { v4.rules = append(v4.rules, r) }
	refuse := func(p netip.Prefix) {
		add(rule{output: true, dst: p, proto: "tcp", verdict: reset})
		add(rule{output: true, dst: p, verdict: prohibit})
	}
	v4.outputAccept = true
	add(rule{lo: true})
	add(rule{tracked: true})
	for _, p := range f.agentFrom {
		if p.Addr().Is4() {
			add(rule{src: p, proto: "tcp", dport: contract.AgentPort})
		}
	}
	add(rule{output: true, lo: true})
	add(rule{output: true, tracked: true})
	for _, a := range f.refuseFirst {
		if a.Is4() {
			refuse(netip.PrefixFrom(a, 32))
		}
	}
	for _, p := range f.controlTo {
		if p.Addr().Is4() {
			add(rule{output: true, dst: p, proto: "tcp", dport: f.controlPort})
		}
	}
	// Docker's embedded DNS server forwards the sandbox's queries from inside
	// this namespace as root; nothing in the sandbox runs as root.
	add(rule{output: true, proto: "udp", dport: 53, root: true})
	add(rule{output: true, proto: "tcp", dport: 53, root: true})
	// What the operator opened (OPENBASE_EGRESS_ALLOW, the proxy pool) wins
	// over the host's addresses: a service on the host is opened on purpose.
	for _, p := range f.allow {
		if p.Addr().Is4() {
			add(rule{output: true, dst: p})
		}
	}
	// On a network without Docker's embedded resolver (the default bridge),
	// the sandbox's own processes query /etc/resolv.conf's nameservers
	// directly on port 53; keep those resolvers reachable on port 53.
	for _, a := range f.dns {
		if a.Is4() && !a.IsLoopback() && !a.IsUnspecified() {
			p := netip.PrefixFrom(a, 32)
			add(rule{output: true, dst: p, proto: "udp", dport: 53})
			add(rule{output: true, dst: p, proto: "tcp", dport: 53})
		}
	}
	// Refuse every other query on port 53 so the session's processes resolve
	// through Docker's embedded resolver (or an allowed range) rather than a
	// public resolver of their choice.
	add(rule{output: true, proto: "udp", dport: 53, verdict: prohibit})
	add(rule{output: true, proto: "tcp", dport: 53, verdict: reset})
	for _, a := range f.host {
		if a.Is4() {
			refuse(netip.PrefixFrom(a, 32))
		}
	}
	for _, p := range netguard.Ranges {
		if p.Addr().Is4() {
			refuse(p)
		}
	}
	v6.rules = []rule{{lo: true}, {output: true, lo: true}}
	return v4, v6
}

// rules renders iptables-restore and ip6tables-restore input.
func (f firewall) rules() (v4, v6 string) {
	t4, t6 := f.tables()
	return t4.iptables(false), t6.iptables(true)
}

// nftables renders the same policy as one nftables ruleset, for nft -f. It
// needs no xtables extension: the owner match becomes meta skuid, which
// kernels without the iptables owner match
// (CONFIG_NETFILTER_XT_MATCH_OWNER) still have. nft loads the whole file in
// one transaction, both families or nothing.
func (f firewall) nftables() string {
	t4, t6 := f.tables()
	return t4.nft("ip") + t6.nft("ip6")
}

func (t table) iptables(ipv6 bool) string {
	var b strings.Builder
	policy := "DROP"
	if t.outputAccept {
		policy = "ACCEPT"
	}
	fmt.Fprintf(&b, "*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT %s [0:0]\n", policy)
	for _, r := range t.rules {
		chain, dir := "INPUT", "-i"
		if r.output {
			chain, dir = "OUTPUT", "-o"
		}
		b.WriteString("-A " + chain)
		if r.lo {
			b.WriteString(" " + dir + " lo")
		}
		if r.tracked {
			b.WriteString(" -m conntrack --ctstate ESTABLISHED,RELATED")
		}
		if r.src.IsValid() {
			b.WriteString(" -s " + r.src.String())
		}
		if r.dst.IsValid() {
			b.WriteString(" -d " + r.dst.String())
		}
		if r.proto != "" {
			b.WriteString(" -p " + r.proto)
		}
		if r.dport != 0 {
			fmt.Fprintf(&b, " --dport %d", r.dport)
		}
		if r.root {
			b.WriteString(" -m owner --uid-owner 0")
		}
		switch r.verdict {
		case accept:
			b.WriteString(" -j ACCEPT\n")
		case reset:
			b.WriteString(" -j REJECT --reject-with tcp-reset\n")
		case prohibit:
			if ipv6 {
				b.WriteString(" -j REJECT --reject-with icmp6-adm-prohibited\n")
			} else {
				b.WriteString(" -j REJECT --reject-with icmp-admin-prohibited\n")
			}
		}
	}
	b.WriteString("COMMIT\n")
	return b.String()
}

// nft renders a table for family ip or ip6. The table is created, deleted
// and created again, so loading it replaces an earlier copy as
// iptables-restore replaces the filter table.
func (t table) nft(family string) string {
	var b strings.Builder
	addr, icmp := "ip", "icmp"
	if family == "ip6" {
		addr, icmp = "ip6", "icmpv6"
	}
	policy := "drop"
	if t.outputAccept {
		policy = "accept"
	}
	fmt.Fprintf(&b, "table %s openbase {}\ndelete table %s openbase\ntable %s openbase {\n", family, family, family)
	for _, c := range []struct {
		name, policy string
		output       bool
	}{{"input", "drop", false}, {"forward", "drop", false}, {"output", policy, true}} {
		fmt.Fprintf(&b, "\tchain %s {\n\t\ttype filter hook %s priority filter; policy %s;\n", c.name, c.name, c.policy)
		for _, r := range t.rules {
			if c.name == "forward" || r.output != c.output {
				continue
			}
			var m []string
			if r.lo {
				if r.output {
					m = append(m, `oifname "lo"`)
				} else {
					m = append(m, `iifname "lo"`)
				}
			}
			if r.tracked {
				m = append(m, "ct state established,related")
			}
			if r.src.IsValid() {
				m = append(m, addr+" saddr "+r.src.String())
			}
			if r.dst.IsValid() {
				m = append(m, addr+" daddr "+r.dst.String())
			}
			switch {
			case r.proto != "" && r.dport != 0:
				m = append(m, fmt.Sprintf("%s dport %d", r.proto, r.dport))
			case r.proto != "":
				m = append(m, "meta l4proto "+r.proto)
			}
			if r.root {
				m = append(m, "meta skuid 0")
			}
			switch r.verdict {
			case accept:
				m = append(m, "accept")
			case reset:
				m = append(m, "reject with tcp reset")
			case prohibit:
				m = append(m, "reject with "+icmp+" admin-prohibited")
			}
			b.WriteString("\t\t" + strings.Join(m, " ") + "\n")
		}
		b.WriteString("\t}\n")
	}
	b.WriteString("}\n")
	return b.String()
}

// firewallFor works out a sandbox's firewall from its network. onInstallation
// says the sandbox is attached to the installation network too
// (joinInstallation).
func (d *Driver) firewallFor(ctx context.Context, containerID, name, control string, onInstallation bool) (firewall, error) {
	self, err := d.locate(ctx)
	if err != nil {
		return firewall{}, err
	}
	host, port, ip, err := controlHost(control)
	if err != nil {
		return firewall{}, err
	}
	n, err := d.c.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if err != nil {
		return firewall{}, err
	}
	f := firewall{controlPort: port}
	var gateways []netip.Addr
	var subnets []netip.Prefix
	for _, c := range n.Network.IPAM.Config {
		if c.Gateway.IsValid() {
			gateways = append(gateways, c.Gateway)
		}
		if c.Subnet.IsValid() {
			subnets = append(subnets, c.Subnet.Masked())
		}
	}
	single := func(a netip.Addr) netip.Prefix { return netip.PrefixFrom(a, a.BitLen()) }
	var replicas []netip.Prefix
	if name == d.cfg.SessionNetwork {
		// Shared network: only the containers that are not sandboxes.
		for _, ep := range n.Network.Containers {
			if strings.HasPrefix(ep.Name, sessionPrefix) || strings.HasPrefix(ep.Name, warmPrefix) {
				continue
			}
			if ep.IPv4Address.IsValid() {
				replicas = append(replicas, single(ep.IPv4Address.Addr()))
			}
		}
	} else {
		// A sandbox's own network: nobody else but the control plane joins.
		replicas = subnets
	}
	if self != "" {
		f.agentFrom, f.controlTo = replicas, replicas
		f.refuseFirst = gateways
		if onInstallation {
			inst, err := d.c.NetworkInspect(ctx, d.cfg.SessionNetwork, client.NetworkInspectOptions{})
			if err != nil {
				return firewall{}, err
			}
			f.controlTo = append(f.controlTo, controlOnInstallation(n.Network.Containers, inst.Network.Containers)...)
		}
	} else {
		for _, g := range gateways {
			f.agentFrom = append(f.agentFrom, single(g))
		}
		addrs := []netip.Addr{ip}
		if !ip.IsValid() {
			if addrs, err = net.DefaultResolver.LookupNetIP(ctx, "ip4", host); err != nil {
				return firewall{}, fmt.Errorf("resolve the control plane's internal address %s: %w", host, err)
			}
		}
		for _, a := range addrs {
			f.controlTo = append(f.controlTo, single(a.Unmap()))
		}
	}
	if f.host, err = d.hostAddresses(ctx, self); err != nil {
		return firewall{}, err
	}
	if f.allow, err = d.allowed(ctx); err != nil {
		return firewall{}, err
	}
	if isDefaultBridge(n.Network) {
		if f.dns, err = d.containerResolvers(ctx, containerID); err != nil {
			return firewall{}, err
		}
	}
	return f, nil
}

// isDefaultBridge reports whether n is Docker's built-in default bridge
// network, which does not run Docker's embedded DNS server (127.0.0.11).
func isDefaultBridge(n network.Inspect) bool {
	return n.Options["com.docker.network.bridge.default_bridge"] == "true"
}

// maxResolvers is how many nameservers of a resolv.conf the C library reads
// (MAXNS); later ones are never queried, so they get no rule.
const maxResolvers = 3

// parseResolvConf extracts the first maxResolvers unique non-loopback IPv4
// nameserver addresses from a resolv.conf file.
func parseResolvConf(text string) []netip.Addr {
	var out []netip.Addr
	for _, line := range strings.Split(text, "\n") {
		if i := strings.IndexAny(line, "#;"); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		a, err := netip.ParseAddr(fields[1])
		if err != nil || !a.Is4() || a.IsLoopback() || a.IsUnspecified() {
			continue
		}
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
		if len(out) == maxResolvers {
			break
		}
	}
	return out
}

// containerResolvers reads /etc/resolv.conf from a started sandbox and
// returns its non-loopback IPv4 nameserver addresses.
func (d *Driver) containerResolvers(ctx context.Context, id string) ([]netip.Addr, error) {
	ex, err := d.c.ExecCreate(ctx, id, client.ExecCreateOptions{
		AttachStdout: true, AttachStderr: true,
		Cmd: []string{"/bin/cat", "/etc/resolv.conf"},
	})
	if err != nil {
		return nil, fmt.Errorf("read sandbox resolv.conf: %w", err)
	}
	att, err := d.c.ExecAttach(ctx, ex.ID, client.ExecAttachOptions{})
	if err != nil {
		return nil, fmt.Errorf("read sandbox resolv.conf: %w", err)
	}
	stop := context.AfterFunc(ctx, att.Close)
	defer stop()
	var out, errOut bytes.Buffer
	_, _ = stdcopy.StdCopy(&out, &errOut, bufio.NewReader(att.Reader))
	att.Close()
	for {
		r, err := d.c.ExecInspect(ctx, ex.ID, client.ExecInspectOptions{})
		if err != nil {
			return nil, fmt.Errorf("read sandbox resolv.conf: %w", err)
		}
		if !r.Running {
			if r.ExitCode != 0 {
				return nil, fmt.Errorf("read sandbox resolv.conf: exit %d: %s", r.ExitCode, strings.TrimSpace(errOut.String()))
			}
			return parseResolvConf(out.String()), nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// allowed is what the operator opened to sandboxes: OPENBASE_EGRESS_ALLOW
// and the proxy pool's addresses.
func (d *Driver) allowed(ctx context.Context) ([]netip.Prefix, error) {
	var allow []netip.Prefix
	for _, s := range d.cfg.EgressAllow {
		if p, err := netip.ParsePrefix(s); err == nil {
			allow = append(allow, p.Masked())
		}
	}
	for _, s := range d.cfg.ProxyPool {
		u, err := url.Parse(s)
		if err != nil {
			continue
		}
		addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", u.Hostname())
		if err != nil {
			return nil, fmt.Errorf("resolve proxy pool host %s: %w", u.Hostname(), err)
		}
		for _, a := range addrs {
			a = a.Unmap()
			allow = append(allow, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	return allow, nil
}

// installationNetwork reads the subnets and gateways of
// OPENBASE_SESSION_NETWORK once.
func (d *Driver) installationNetwork(ctx context.Context) ([]netip.Prefix, []netip.Addr, error) {
	d.iso.instMu.Lock()
	defer d.iso.instMu.Unlock()
	if d.iso.instRead {
		return d.iso.instSubnets, d.iso.instGateways, nil
	}
	n, err := d.c.NetworkInspect(ctx, d.cfg.SessionNetwork, client.NetworkInspectOptions{})
	if err != nil {
		return nil, nil, err
	}
	var subnets []netip.Prefix
	var gateways []netip.Addr
	for _, c := range n.Network.IPAM.Config {
		if c.Subnet.IsValid() {
			subnets = append(subnets, c.Subnet.Masked())
		}
		if c.Gateway.IsValid() {
			gateways = append(gateways, c.Gateway)
		}
	}
	d.iso.instSubnets, d.iso.instGateways, d.iso.instRead = subnets, gateways, true
	return subnets, gateways, nil
}

// needsInstallation reports whether an allowed range holds an address on the
// installation network other than its gateway. The gateway is the host, which
// a sandbox reaches through its own network; a container on the installation
// network (a staging app, a test fixture) it can neither route to nor look up
// by name from a network of its own.
func needsInstallation(allow, subnets []netip.Prefix, gateways []netip.Addr) bool {
	for _, p := range allow {
		for _, s := range subnets {
			if !p.Overlaps(s) {
				continue
			}
			if p.IsSingleIP() && slices.Contains(gateways, p.Addr()) {
				continue
			}
			return true
		}
	}
	return false
}

// joinInstallation also attaches a created sandbox to the installation
// network when the operator allowed sessions to reach something on it, and
// reports whether it did. The sandbox's firewall still refuses every address
// there that is not allowed, except the control plane's internal port, and
// admits nothing from it.
func (d *Driver) joinInstallation(ctx context.Context, id string) (bool, error) {
	subnets, gateways, err := d.installationNetwork(ctx)
	if err != nil {
		return false, fmt.Errorf("inspect the session network: %w", err)
	}
	allow, err := d.allowed(ctx)
	if err != nil {
		return false, err
	}
	if !needsInstallation(allow, subnets, gateways) {
		return false, nil
	}
	if _, err := d.c.NetworkConnect(ctx, d.cfg.SessionNetwork, client.NetworkConnectOptions{Container: id, EndpointConfig: &network.EndpointSettings{}}); err != nil {
		return false, fmt.Errorf("attach the sandbox to %s for OPENBASE_EGRESS_ALLOW: %w", d.cfg.SessionNetwork, err)
	}
	return true, nil
}

// controlOnInstallation lists, for a sandbox attached to the installation
// network too, the control plane's addresses there: those of the containers
// on the sandbox's own network that are not sandboxes (the replicas). The
// control plane carries the name sandboxes call it by on the installation
// network as well, and Docker's DNS answers that name from there, so without
// them the sandbox could not reach the control plane at all (no downloads, no
// saved context). Only the internal port is opened to them.
func controlOnInstallation(own, inst map[string]network.EndpointResource) []netip.Prefix {
	var out []netip.Prefix
	for id, ep := range own {
		if strings.HasPrefix(ep.Name, sessionPrefix) || strings.HasPrefix(ep.Name, warmPrefix) {
			continue
		}
		if e, ok := inst[id]; ok && e.IPv4Address.IsValid() {
			a := e.IPv4Address.Addr()
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	slices.SortFunc(out, func(a, b netip.Prefix) int { return a.Addr().Compare(b.Addr()) })
	return out
}

// hostAddresses lists the host's own addresses, refreshed every
// hostAddressTTL. A control plane in the host's network namespace reads its
// interfaces; one in a container runs the browser image once on the host's
// network to read them.
func (d *Driver) hostAddresses(ctx context.Context, self string) ([]netip.Addr, error) {
	d.iso.hostMu.Lock()
	defer d.iso.hostMu.Unlock()
	if !d.iso.hostAt.IsZero() && time.Since(d.iso.hostAt) < hostAddressTTL {
		return d.iso.host, nil
	}
	var raw []string
	if self == "" {
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			return nil, err
		}
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				raw = append(raw, ipn.IP.String())
			}
		}
	} else {
		var err error
		if raw, err = d.readHostAddresses(ctx); err != nil {
			return nil, fmt.Errorf("list the host's addresses for the sandbox firewall: %w", err)
		}
	}
	var out []netip.Addr
	for _, s := range raw {
		a, err := netip.ParseAddr(s)
		if err != nil || a.IsLoopback() {
			continue
		}
		out = append(out, a.Unmap())
	}
	d.iso.host, d.iso.hostAt = out, time.Now()
	return out, nil
}

func (d *Driver) readHostAddresses(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	created, err := d.c.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config: &container.Config{Image: d.cfg.BrowserImage, Entrypoint: []string{"/usr/local/bin/openbase-agent", "host-addresses"},
			Labels: map[string]string{hostAddressesLabel: "true", networkLabel: d.cfg.SessionNetwork}},
		HostConfig: &container.HostConfig{
			NetworkMode: network.NetworkHost, CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges"},
			ReadonlyRootfs: true, Resources: container.Resources{Memory: 64 << 20, PidsLimit: new(int64(16)), Ulimits: noCoreDumps()},
		},
	})
	if err != nil {
		return nil, err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		_, _ = d.c.ContainerRemove(cleanup, created.ID, client.ContainerRemoveOptions{Force: true})
	}()
	wait := d.c.ContainerWait(ctx, created.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNextExit})
	if _, err := d.c.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		return nil, err
	}
	select {
	case err := <-wait.Error:
		return nil, err
	case res := <-wait.Result:
		if res.StatusCode != 0 {
			return nil, fmt.Errorf("exit %d", res.StatusCode)
		}
	}
	logs, err := d.c.ContainerLogs(ctx, created.ID, client.ContainerLogsOptions{ShowStdout: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = logs.Close() }()
	var out, errOut bytes.Buffer
	if _, err := stdcopy.StdCopy(&out, &errOut, bufio.NewReader(logs)); err != nil {
		return nil, err
	}
	var addrs []string
	if err := json.Unmarshal(out.Bytes(), &addrs); err != nil {
		return nil, fmt.Errorf("parse host addresses: %w", err)
	}
	return addrs, nil
}

// applyFirewall loads the firewall into a started sandbox. The agent starts
// nothing until it is in place (contract.FirewallMarker).
func (d *Driver) applyFirewall(ctx context.Context, id string, f firewall) error {
	v4, v6 := f.rules()
	ex, err := d.c.ExecCreate(ctx, id, client.ExecCreateOptions{
		User: "0:0", Privileged: true, AttachStdout: true, AttachStderr: true,
		Env: []string{contract.EnvFirewallV4 + "=" + v4, contract.EnvFirewallV6 + "=" + v6, contract.EnvFirewallNft + "=" + f.nftables()},
		Cmd: []string{"/usr/local/bin/openbase-agent", "firewall"},
	})
	if err != nil {
		return fmt.Errorf("sandbox firewall: %w", err)
	}
	att, err := d.c.ExecAttach(ctx, ex.ID, client.ExecAttachOptions{})
	if err != nil {
		return fmt.Errorf("sandbox firewall: %w", err)
	}
	stop := context.AfterFunc(ctx, att.Close)
	defer stop()
	var out bytes.Buffer
	_, _ = stdcopy.StdCopy(&out, &out, bufio.NewReader(att.Reader))
	att.Close()
	for {
		r, err := d.c.ExecInspect(ctx, ex.ID, client.ExecInspectOptions{})
		if err != nil {
			return fmt.Errorf("sandbox firewall: %w", err)
		}
		if !r.Running {
			if r.ExitCode != 0 {
				return fmt.Errorf("sandbox firewall: exit %d: %s", r.ExitCode, strings.TrimSpace(out.String()))
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}
