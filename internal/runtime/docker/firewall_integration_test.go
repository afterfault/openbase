// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package docker

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/dockertest"
)

func dockerRun(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func mustDocker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := dockerRun(t, "", args...)
	if err != nil {
		t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return out
}

// fwSandbox is a container from the browser image as a session runs it (its
// own bridge network, no capabilities, the browser's user), with a peer on
// the same network standing in for another sandbox.
type fwSandbox struct {
	name, peer, ip, peerIP string
	gateway                netip.Addr
}

func newFwSandbox(t *testing.T) fwSandbox {
	t.Helper()
	id := uuid.NewString()[:8]
	s := fwSandbox{name: "obfw-" + id, peer: "obfw-peer-" + id}
	netName := "obfw-" + id
	mustDocker(t, append(append([]string{"network", "create"}, dockertest.LabelArgs()...), netName)...)
	t.Cleanup(func() { dockertest.RemoveNetworks(t, netName) })
	for _, n := range []string{s.name, s.peer} {
		args := append([]string{"run", "-d", "--name", n, "--network", netName, "--cap-drop", "ALL", "--security-opt", "no-new-privileges"}, dockertest.LabelArgs()...)
		mustDocker(t, append(args, "--entrypoint", "sleep", config.IntegrationImage(), "infinity")...)
		t.Cleanup(func() { dockertest.RemoveContainers(t, n) })
	}
	s.ip = mustDocker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", s.name)
	s.peerIP = mustDocker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", s.peer)
	gw, err := netip.ParseAddr(mustDocker(t, "network", "inspect", "-f", "{{range .IPAM.Config}}{{.Gateway}}{{end}}", netName))
	if err != nil {
		t.Fatal(err)
	}
	s.gateway = gw
	return s
}

// asRoot runs a program in the sandbox as root with every capability, as the
// runtime runs "openbase-agent firewall".
func (s fwSandbox) asRoot(t *testing.T, stdin string, cmd ...string) (string, error) {
	return dockerRun(t, stdin, append([]string{"exec", "-i", "--privileged", "-u", "0:0", s.name}, cmd...)...)
}

// listenHost listens on every address of the host, where the control plane
// runs in this test.
func listenHost(t *testing.T) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

func hostIPv4(t *testing.T) []netip.Addr {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var out []netip.Addr
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(ipn.IP); ok && ip.Unmap().Is4() && !ip.IsLoopback() {
				out = append(out, ip.Unmap())
			}
		}
	}
	return out
}

// dnsQuery is a query for example.com's A record, sent by bash over UDP.
const dnsQuery = `\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07example\x03com\x00\x00\x01\x00\x01`

// fwProbes runs every probe against a sandbox whose firewall is loaded and
// returns "probe -> result". internet says the host reaches the internet;
// without it the probes that need it are left out of both forms alike.
func fwProbes(t *testing.T, s fwSandbox, f firewall, control, other uint16, internet bool) map[string]string {
	t.Helper()
	var b strings.Builder
	tcp := func(name, host string, port uint16) {
		fmt.Fprintf(&b, "if timeout 3 bash -c 'exec 3<>/dev/tcp/%s/%d' 2>/dev/null; then echo '%s open'; else echo '%s closed'; fi\n", host, port, name, name)
	}
	udpDNS := func(name, host string) {
		fmt.Fprintf(&b, "r=$(timeout 3 bash -c 'exec 3<>/dev/udp/%s/53 && printf \"%s\" >&3 && head -c 2 <&3 | od -An -tx1' 2>/dev/null | tr -d ' \\n'); if [ \"$r\" = 1234 ]; then echo '%s open'; else echo '%s closed'; fi\n", host, dnsQuery, name, name)
	}
	resolve := func(name, host string) {
		fmt.Fprintf(&b, "if timeout 5 getent hosts %s >/dev/null; then echo '%s resolves'; else echo '%s fails'; fi\n", host, name, name)
	}
	gw := s.gateway.String()
	tcp("control plane port on the gateway", gw, control)
	tcp("another port on the gateway", gw, other)
	for _, a := range f.host {
		if a.Is4() && a != s.gateway {
			tcp("host address "+a.String()+" control port", a.String(), control)
			tcp("host address "+a.String()+" other port", a.String(), other)
		}
	}
	tcp("cloud metadata", "169.254.169.254", 80)
	tcp("the default Docker bridge", "172.17.0.1", 22)
	udpDNS("UDP DNS to the gateway", gw)
	tcp("TCP DNS to the gateway", gw, 53)
	resolve("the peer sandbox by name", s.peer)
	if internet {
		udpDNS("UDP DNS to a public resolver", "8.8.8.8")
		udpDNS("UDP DNS to another public resolver", "1.1.1.1")
		tcp("TCP DNS to a public resolver", "8.8.8.8", 53)
		resolve("a public name through the Docker resolver", "example.com")
		tcp("a public HTTPS server", "1.1.1.1", 443)
	}
	out, err := dockerRun(t, "", "exec", "-u", "10001:10001", s.name, "bash", "-c", b.String())
	if err != nil {
		t.Fatalf("probes: %v: %s", err, out)
	}
	got := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if i := strings.LastIndexByte(line, ' '); i > 0 {
			got[line[:i]] = line[i+1:]
		}
	}
	// Root, as Docker's resolver forwards, may still query a public resolver.
	if internet {
		r, err := dockerRun(t, "", "exec", "-u", "0:0", s.name, "bash", "-c", "if timeout 3 bash -c 'exec 3<>/dev/tcp/8.8.8.8/53' 2>/dev/null; then echo open; else echo closed; fi")
		if err != nil {
			t.Fatal(err)
		}
		got["TCP DNS to a public resolver, as root"] = r
	}
	// Inbound: the control plane (from the gateway) reaches the agent port;
	// a port the agent does not use and the peer sandbox are dropped. A
	// closed port that answers with a reset was admitted; silence means
	// the firewall dropped the packet.
	inbound := func(name, from string, port int) {
		var err error
		if from == "host" {
			var c net.Conn
			c, err = net.DialTimeout("tcp", net.JoinHostPort(s.ip, strconv.Itoa(port)), 2*time.Second)
			if c != nil {
				_ = c.Close()
			}
		} else {
			var out string
			out, err = dockerRun(t, "", "exec", s.peer, "bash", "-c", fmt.Sprintf("timeout 3 bash -c 'exec 3<>/dev/tcp/%s/%d'", s.ip, port))
			if err != nil && strings.Contains(out, "refused") {
				err = errors.New("connection refused")
			}
		}
		switch {
		case err == nil, strings.Contains(fmt.Sprint(err), "refused"):
			got[name] = "admitted"
		default:
			got[name] = "dropped"
		}
	}
	inbound("agent port from the control plane", "host", contract.AgentPort)
	inbound("another port from the control plane", "host", contract.AgentPort+1)
	inbound("agent port from the peer sandbox", "peer", contract.AgentPort)
	// IPv6 admits only loopback whatever the form: both chains drop.
	rules, err := s.asRoot(t, "", "/usr/sbin/nft", "list", "ruleset")
	if err != nil {
		t.Fatalf("nft list ruleset: %v: %s", err, rules)
	}
	got["IPv6 input and output drop"] = "no"
	for _, tbl := range strings.Split(rules, "\ntable ")[1:] {
		if strings.HasPrefix(tbl, "ip6 ") && strings.Contains(tbl, "hook input priority filter; policy drop;") && strings.Contains(tbl, "hook output priority filter; policy drop;") {
			got["IPv6 input and output drop"] = "yes"
		}
	}
	return got
}

// TestFirewallFormsOnKernel loads each form of the session firewall into a
// sandbox's network namespace and runs the same probes against both: they
// must allow and refuse the same things, and what the policy says. A form
// this kernel cannot load (iptables without the owner match) is reported;
// the test fails if neither loads.
func TestFirewallFormsOnKernel(t *testing.T) {
	control, other := listenHost(t), listenHost(t)
	results := map[string]map[string]string{}
	var internet bool
	for _, form := range []string{"iptables", "nftables"} {
		s := newFwSandbox(t)
		if form == "iptables" {
			_, err := dockerRun(t, "", "exec", "-u", "10001:10001", s.name, "bash", "-c", "timeout 5 bash -c 'exec 3<>/dev/tcp/1.1.1.1/443'")
			internet = err == nil
			t.Logf("internet reachable: %v", internet)
		}
		f := firewall{
			agentFrom: []netip.Prefix{netip.PrefixFrom(s.gateway, 32)}, controlTo: []netip.Prefix{netip.PrefixFrom(s.gateway, 32)},
			controlPort: control, host: hostIPv4(t),
		}
		v4, v6 := f.rules()
		var loaded bool
		switch form {
		case "iptables":
			out, err := s.asRoot(t, v4, "/usr/sbin/iptables-nft-restore")
			if err != nil {
				t.Logf("the iptables form does not load on this kernel: %v: %s", err, out)
				continue
			}
			if out, err := s.asRoot(t, v6, "/usr/sbin/ip6tables-nft-restore"); err != nil {
				t.Fatalf("ip6tables: %v: %s", err, out)
			}
			loaded = true
		case "nftables":
			out, err := s.asRoot(t, f.nftables(), "/usr/sbin/nft", "-f", "-")
			if err != nil {
				t.Logf("the nftables form does not load on this kernel: %v: %s", err, out)
				continue
			}
			loaded = true
		}
		if loaded {
			results[form] = fwProbes(t, s, f, control, other, internet)
		}
	}
	if len(results) == 0 {
		t.Fatal("neither form of the firewall loads on this kernel")
	}
	for form, got := range results {
		for _, name := range slices.Sorted(maps.Keys(got)) {
			want := "closed"
			switch {
			case name == "control plane port on the gateway", name == "a public HTTPS server", name == "TCP DNS to a public resolver, as root":
				want = "open"
			case name == "the peer sandbox by name", name == "a public name through the Docker resolver":
				want = "resolves"
			case name == "agent port from the control plane":
				want = "admitted"
			case strings.HasPrefix(name, "another port from"), strings.HasPrefix(name, "agent port from the peer"):
				want = "dropped"
			case name == "IPv6 input and output drop":
				want = "yes"
			}
			if got[name] != want {
				t.Errorf("%s: %s is %s, want %s", form, name, got[name], want)
			}
		}
		t.Logf("%s: %d probes: %v", form, len(got), got)
	}
	if a, b := results["iptables"], results["nftables"]; a != nil && b != nil && !maps.Equal(a, b) {
		t.Errorf("the two forms differ:\niptables %v\nnftables %v", a, b)
	}
	if len(results) == 1 {
		t.Logf("only %v loads on this kernel; the forms were compared with the policy, not with each other", slices.Collect(maps.Keys(results)))
	}
}

// TestFirewallAgentLoads runs "openbase-agent firewall" as the runtime does,
// with both forms, on this kernel: it loads one of them whole and writes the
// marker the agent waits for.
func TestFirewallAgentLoads(t *testing.T) {
	s := newFwSandbox(t)
	f := firewall{agentFrom: []netip.Prefix{netip.PrefixFrom(s.gateway, 32)}, controlTo: []netip.Prefix{netip.PrefixFrom(s.gateway, 32)}, controlPort: 8081}
	v4, v6 := f.rules()
	out, err := dockerRun(t, "", "exec", "--privileged", "-u", "0:0",
		"-e", contract.EnvFirewallV4+"="+v4, "-e", contract.EnvFirewallV6+"="+v6, "-e", contract.EnvFirewallNft+"="+f.nftables(),
		s.name, "/usr/local/bin/openbase-agent", "firewall")
	if err != nil {
		t.Fatalf("openbase-agent firewall: %v: %s", err, out)
	}
	mustDocker(t, "exec", s.name, "test", "-f", contract.FirewallMarker)
	rules, err := s.asRoot(t, "", "/usr/sbin/nft", "list", "ruleset")
	if err != nil {
		t.Fatal(err)
	}
	switch native, xt := strings.Contains(rules, "table ip openbase"), strings.Contains(rules, "table ip filter"); {
	case native && !xt:
		t.Log("loaded the nftables form (no iptables owner match on this kernel)")
	case xt && !native:
		t.Log("loaded the iptables form")
	default:
		t.Fatalf("loaded both forms or neither:\n%s", rules)
	}
}
