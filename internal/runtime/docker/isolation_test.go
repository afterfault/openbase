// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/network"

	"github.com/afterfault/openbase/internal/config"
)

func pfx(s string) netip.Prefix { return netip.MustParsePrefix(s) }

// The firewall's order is what makes it hold: the gateway (the host, when
// the control plane is a container) is refused before the control plane's
// subnet is allowed, the operator's allow list comes before the host's
// addresses, and every special range after both.
func TestFirewallRules(t *testing.T) {
	f := firewall{
		agentFrom:   []netip.Prefix{pfx("10.216.4.0/24")},
		refuseFirst: []netip.Addr{netip.MustParseAddr("10.216.4.1")},
		controlTo:   []netip.Prefix{pfx("10.216.4.0/24")},
		controlPort: 8081,
		host:        []netip.Addr{netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("fe80::1")},
		allow:       []netip.Prefix{pfx("10.9.0.0/16")},
	}
	v4, v6 := f.rules()
	order := []string{
		":INPUT DROP",
		"-A INPUT -s 10.216.4.0/24 -p tcp --dport 9223 -j ACCEPT",
		"-A OUTPUT -d 10.216.4.1/32 -p tcp -j REJECT --reject-with tcp-reset",
		"-A OUTPUT -d 10.216.4.0/24 -p tcp --dport 8081 -j ACCEPT",
		"-A OUTPUT -p udp --dport 53 -m owner --uid-owner 0 -j ACCEPT",
		"-A OUTPUT -p tcp --dport 53 -m owner --uid-owner 0 -j ACCEPT",
		"-A OUTPUT -d 10.9.0.0/16 -j ACCEPT",
		"-A OUTPUT -p udp --dport 53 -j REJECT --reject-with icmp-admin-prohibited",
		"-A OUTPUT -p tcp --dport 53 -j REJECT --reject-with tcp-reset",
		"-A OUTPUT -d 203.0.113.7/32 -p tcp -j REJECT",
		"-A OUTPUT -d 10.0.0.0/8 -p tcp -j REJECT",
		"-A OUTPUT -d 127.0.0.0/8 -p tcp -j REJECT",
		"-A OUTPUT -d 169.254.0.0/16 -p tcp -j REJECT",
		"COMMIT",
	}
	at := 0
	for _, want := range order {
		i := strings.Index(v4[at:], want)
		if i < 0 {
			t.Fatalf("missing or out of order: %q\n%s", want, v4)
		}
		at += i + len(want)
	}
	if strings.Contains(v4, "fe80") || strings.Contains(v4, "-A INPUT -p") {
		t.Fatalf("an IPv6 address or an open INPUT rule in the IPv4 rules:\n%s", v4)
	}
	if !strings.Contains(v6, ":OUTPUT DROP") || strings.Count(v6, "ACCEPT") != 2 {
		t.Fatalf("IPv6 must admit only loopback:\n%s", v6)
	}
}

// A sandbox's DNS queries leave as root only through Docker's resolver; no
// other unrestricted port 53 accept rule may exist, or a page could tunnel
// through any resolver.
func TestFirewallDNSIsRootOnly(t *testing.T) {
	v4, _ := firewall{controlPort: 8081}.rules()
	for _, line := range strings.Split(v4, "\n") {
		if strings.Contains(line, "--dport 53") && strings.HasSuffix(line, "-j ACCEPT") && !strings.Contains(line, "--uid-owner 0") {
			t.Fatalf("unowned DNS rule %q", line)
		}
	}
}

func TestRunsOn(t *testing.T) {
	d := &Driver{cfg: config.Config{SessionNetwork: "openbase-sessions"}}
	for _, c := range []struct {
		labels map[string]string
		mode   string
		want   string
		ok     bool
	}{
		// Sandboxes started before per-session networks.
		{map[string]string{}, "openbase-sessions", "openbase-sessions", true},
		{map[string]string{sessionNetLabel: "openbase-sessions-ab12", networkLabel: "openbase-sessions"}, "openbase-sessions-ab12", "openbase-sessions-ab12", true},
		// Another installation's network, or a label that does not match.
		{map[string]string{sessionNetLabel: "openbase-sessions-ab12", networkLabel: "openbase-sessions-dev"}, "openbase-sessions-ab12", "", false},
		{map[string]string{sessionNetLabel: "other-ab12", networkLabel: "openbase-sessions"}, "other-ab12", "", false},
		{map[string]string{sessionNetLabel: "openbase-sessions-ab12", networkLabel: "openbase-sessions"}, "bridge", "", false},
		{map[string]string{}, "bridge", "", false},
	} {
		got, ok := d.runsOn(c.labels, c.mode)
		if got != c.want || ok != c.ok {
			t.Errorf("%v on %s: %q %v", c.labels, c.mode, got, ok)
		}
	}
	d.cfg.SharedSessionNetwork = true
	if n := d.sessionNetworkName("ab12"); n != "openbase-sessions" {
		t.Fatalf("shared network name %s", n)
	}
	d.cfg.SharedSessionNetwork = false
	if n := d.sessionNetworkName("ab12"); n != "openbase-sessions-ab12" {
		t.Fatalf("per-session network name %s", n)
	}
}

func TestControlHost(t *testing.T) {
	for in, want := range map[string]string{"http://openbase:8081": "openbase 8081 false", "http://10.0.0.5:8081": "10.0.0.5 8081 true", "https://cp.internal": "cp.internal 443 false"} {
		h, p, ip, err := controlHost(in)
		if err != nil {
			t.Fatal(err)
		}
		got := fmt.Sprintf("%s %d %v", h, p, ip.IsValid())
		if got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	if _, _, _, err := controlHost("::bad"); err == nil {
		t.Fatal("bad URL accepted")
	}
}

// A sandbox joins the installation network only when something allowed is
// on it: a container's address there or a range over its subnet, not its
// gateway (the host) or a range elsewhere.
func TestNeedsInstallation(t *testing.T) {
	subnets := []netip.Prefix{pfx("172.30.0.0/16")}
	gateways := []netip.Addr{netip.MustParseAddr("172.30.0.1")}
	for _, c := range []struct {
		allow string
		want  bool
	}{
		{"", false},
		{"172.30.0.5/32", true},
		{"172.30.4.0/24", true},
		{"172.16.0.0/12", true},
		{"172.30.0.1/32", false},
		{"172.30.0.1/32,10.20.0.0/16", false},
		{"172.31.0.5/32", false},
		{"10.0.0.0/8", false},
	} {
		var allow []netip.Prefix
		for _, s := range strings.Split(c.allow, ",") {
			if s != "" {
				allow = append(allow, pfx(s))
			}
		}
		if got := needsInstallation(allow, subnets, gateways); got != c.want {
			t.Errorf("allow %q: joins the installation network %v, want %v", c.allow, got, c.want)
		}
	}
}

// A sandbox attached to the installation network too reaches the control
// plane there only: its replicas' addresses on that network, never another
// sandbox's or another container's.
func TestControlOnInstallation(t *testing.T) {
	ep := func(name, ip string) network.EndpointResource {
		return network.EndpointResource{Name: name, IPv4Address: pfx(ip)}
	}
	own := map[string]network.EndpointResource{
		"cp1": ep("openbase-1", "10.9.0.2/24"),
		"cp2": ep("openbase-2", "10.9.0.4/24"),
		"sb":  ep(sessionPrefix+"a", "10.9.0.3/24"),
	}
	inst := map[string]network.EndpointResource{
		"cp1":     ep("openbase-1", "172.30.0.3/16"),
		"sb":      ep(sessionPrefix+"a", "172.30.0.9/16"),
		"fixture": ep("fixture-1", "172.30.0.5/16"),
		"other":   ep(warmPrefix+"b", "172.30.0.6/16"),
	}
	got := controlOnInstallation(own, inst)
	if want := []netip.Prefix{pfx("172.30.0.3/32")}; !slices.Equal(got, want) {
		t.Fatalf("controlOnInstallation = %v, want %v", got, want)
	}
	v4, _ := firewall{controlTo: got, controlPort: 8081}.rules()
	if !strings.Contains(v4, "-A OUTPUT -d 172.30.0.3/32 -p tcp --dport 8081 -j ACCEPT") {
		t.Fatalf("the control plane's installation address is not opened on its port:\n%s", v4)
	}
	if strings.Contains(v4, "172.30.0.5") || strings.Contains(v4, "172.30.0.6") {
		t.Fatalf("a container other than the control plane is opened:\n%s", v4)
	}
}

func TestParseResolvConf(t *testing.T) {
	in := `
# Generated by Docker Engine.
nameserver 127.0.0.11
nameserver 127.0.0.53
nameserver 0.0.0.0
nameserver 8.8.8.8 # inline comment
nameserver 10.0.0.2; semicolon comment
nameserver 8.8.8.8
nameserver 2001:4860:4860::8888
nameserver ::ffff:1.1.1.1
nameserver not-an-ip
nameserver
search example.test
options ndots:0
`
	got := parseResolvConf(in)
	want := []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("10.0.0.2")}
	if !slices.Equal(got, want) {
		t.Fatalf("parseResolvConf = %v, want %v", got, want)
	}
	if got := parseResolvConf("nameserver 127.0.0.11\n"); len(got) != 0 {
		t.Fatalf("loopback-only resolv.conf returned %v", got)
	}
	// Only the nameservers the C library would query get a rule.
	many := "nameserver 127.0.0.11\nnameserver 9.9.9.9\nnameserver 9.9.9.9\nnameserver 8.8.8.8\nnameserver 1.1.1.1\nnameserver 1.0.0.1\n"
	if got, want := parseResolvConf(many), []netip.Addr{netip.MustParseAddr("9.9.9.9"), netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("1.1.1.1")}; !slices.Equal(got, want) {
		t.Fatalf("parseResolvConf = %v, want the first %d: %v", got, maxResolvers, want)
	}
}

func TestIsDefaultBridge(t *testing.T) {
	if isDefaultBridge(network.Inspect{}) {
		t.Fatal("empty network treated as default bridge")
	}
	if isDefaultBridge(network.Inspect{Options: map[string]string{"com.docker.network.bridge.default_bridge": "false"}}) {
		t.Fatal("user-defined bridge treated as default bridge")
	}
	if !isDefaultBridge(network.Inspect{Options: map[string]string{"com.docker.network.bridge.default_bridge": "true"}}) {
		t.Fatal("default bridge not detected")
	}
}
