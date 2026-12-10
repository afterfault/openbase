// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"fmt"
	"math/rand/v2"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/netguard"
)

func addr(s string) netip.Addr { return netip.MustParseAddr(s) }

// sample has a value in every field, IPv6 ones included (the IPv4 table
// leaves them out).
var sample = firewall{
	agentFrom:   []netip.Prefix{pfx("10.216.4.0/24"), pfx("fd00::/64")},
	refuseFirst: []netip.Addr{addr("10.216.4.1"), addr("fd00::1")},
	controlTo:   []netip.Prefix{pfx("10.216.4.0/24"), pfx("172.30.0.5/32")},
	controlPort: 8081,
	host:        []netip.Addr{addr("203.0.113.7"), addr("fe80::1")},
	allow:       []netip.Prefix{pfx("10.9.0.0/16"), pfx("2001:db8::/32")},
}

// The IPv4 and IPv6 iptables-restore golden output for sample.
func TestFirewallIptablesUnchanged(t *testing.T) {
	var want strings.Builder
	want.WriteString(`*filter
:INPUT DROP [0:0]
:FORWARD DROP [0:0]
:OUTPUT ACCEPT [0:0]
-A INPUT -i lo -j ACCEPT
-A INPUT -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
-A INPUT -s 10.216.4.0/24 -p tcp --dport 9223 -j ACCEPT
-A OUTPUT -o lo -j ACCEPT
-A OUTPUT -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
-A OUTPUT -d 10.216.4.1/32 -p tcp -j REJECT --reject-with tcp-reset
-A OUTPUT -d 10.216.4.1/32 -j REJECT --reject-with icmp-admin-prohibited
-A OUTPUT -d 10.216.4.0/24 -p tcp --dport 8081 -j ACCEPT
-A OUTPUT -d 172.30.0.5/32 -p tcp --dport 8081 -j ACCEPT
-A OUTPUT -p udp --dport 53 -m owner --uid-owner 0 -j ACCEPT
-A OUTPUT -p tcp --dport 53 -m owner --uid-owner 0 -j ACCEPT
-A OUTPUT -d 10.9.0.0/16 -j ACCEPT
-A OUTPUT -p udp --dport 53 -j REJECT --reject-with icmp-admin-prohibited
-A OUTPUT -p tcp --dport 53 -j REJECT --reject-with tcp-reset
-A OUTPUT -d 203.0.113.7/32 -p tcp -j REJECT --reject-with tcp-reset
-A OUTPUT -d 203.0.113.7/32 -j REJECT --reject-with icmp-admin-prohibited
`)
	for _, p := range netguard.Ranges {
		if p.Addr().Is4() {
			fmt.Fprintf(&want, "-A OUTPUT -d %s -p tcp -j REJECT --reject-with tcp-reset\n-A OUTPUT -d %s -j REJECT --reject-with icmp-admin-prohibited\n", p, p)
		}
	}
	want.WriteString("COMMIT\n")
	v4, v6 := sample.rules()
	if v4 != want.String() {
		t.Errorf("IPv4 iptables input changed:\n%s\nwant:\n%s", v4, want.String())
	}
	if want6 := "*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT DROP [0:0]\n-A INPUT -i lo -j ACCEPT\n-A OUTPUT -o lo -j ACCEPT\nCOMMIT\n"; v6 != want6 {
		t.Errorf("IPv6 iptables input changed:\n%s", v6)
	}
}

// The native form: one file, both families, each table replaced whole.
func TestFirewallNftables(t *testing.T) {
	got := sample.nftables()
	for _, want := range []string{
		"table ip openbase {}\ndelete table ip openbase\ntable ip openbase {\n\tchain input {\n\t\ttype filter hook input priority filter; policy drop;\n" +
			"\t\tiifname \"lo\" accept\n\t\tct state established,related accept\n\t\tip saddr 10.216.4.0/24 tcp dport 9223 accept\n\t}\n" +
			"\tchain forward {\n\t\ttype filter hook forward priority filter; policy drop;\n\t}\n" +
			"\tchain output {\n\t\ttype filter hook output priority filter; policy accept;\n" +
			"\t\toifname \"lo\" accept\n\t\tct state established,related accept\n" +
			"\t\tip daddr 10.216.4.1/32 meta l4proto tcp reject with tcp reset\n" +
			"\t\tip daddr 10.216.4.1/32 reject with icmp admin-prohibited\n" +
			"\t\tip daddr 10.216.4.0/24 tcp dport 8081 accept\n" +
			"\t\tip daddr 172.30.0.5/32 tcp dport 8081 accept\n" +
			"\t\tudp dport 53 meta skuid 0 accept\n" +
			"\t\ttcp dport 53 meta skuid 0 accept\n" +
			"\t\tip daddr 10.9.0.0/16 accept\n" +
			"\t\tudp dport 53 reject with icmp admin-prohibited\n" +
			"\t\ttcp dport 53 reject with tcp reset\n" +
			"\t\tip daddr 203.0.113.7/32 meta l4proto tcp reject with tcp reset\n",
		"\t\tip daddr 169.254.0.0/16 meta l4proto tcp reject with tcp reset\n\t\tip daddr 169.254.0.0/16 reject with icmp admin-prohibited\n",
		"table ip6 openbase {}\ndelete table ip6 openbase\ntable ip6 openbase {\n\tchain input {\n\t\ttype filter hook input priority filter; policy drop;\n" +
			"\t\tiifname \"lo\" accept\n\t}\n\tchain forward {\n\t\ttype filter hook forward priority filter; policy drop;\n\t}\n" +
			"\tchain output {\n\t\ttype filter hook output priority filter; policy drop;\n\t\toifname \"lo\" accept\n\t}\n}\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("native ruleset lacks\n%s\nin\n%s", want, got)
		}
	}
	if strings.Contains(got, "fd00") || strings.Contains(got, "fe80") || strings.Contains(got, "2001:db8") {
		t.Fatalf("an IPv6 address in the native ruleset:\n%s", got)
	}
}

// In the native form too, port 53 is accepted only for root's sockets.
func TestFirewallNftDNSIsRootOnly(t *testing.T) {
	for _, line := range strings.Split(sample.nftables(), "\n") {
		if strings.Contains(line, "dport 53 ") && strings.HasSuffix(line, " accept") && !strings.Contains(line, "meta skuid 0") {
			t.Fatalf("unowned DNS rule %q", line)
		}
	}
}

// parseIptables reads iptables-restore input back into rules, refusing
// anything else.
func parseIptables(in string) (table, error) {
	var t table
	lines := strings.Split(strings.TrimSuffix(in, "\n"), "\n")
	if len(lines) < 5 || lines[0] != "*filter" || lines[1] != ":INPUT DROP [0:0]" || lines[2] != ":FORWARD DROP [0:0]" || lines[len(lines)-1] != "COMMIT" {
		return t, fmt.Errorf("bad frame %q", in)
	}
	switch lines[3] {
	case ":OUTPUT ACCEPT [0:0]":
		t.outputAccept = true
	case ":OUTPUT DROP [0:0]":
	default:
		return t, fmt.Errorf("bad OUTPUT policy %q", lines[3])
	}
	for _, line := range lines[4 : len(lines)-1] {
		f := strings.Fields(line)
		if len(f) < 4 || f[0] != "-A" {
			return t, fmt.Errorf("bad rule %q", line)
		}
		var r rule
		switch f[1] {
		case "INPUT":
		case "OUTPUT":
			r.output = true
		default:
			return t, fmt.Errorf("bad chain %q", line)
		}
		f = f[2:]
		for len(f) > 0 {
			var err error
			n := 2
			switch {
			case f[0] == "-i" && f[1] == "lo" && !r.output, f[0] == "-o" && f[1] == "lo" && r.output:
				r.lo = true
			case f[0] == "-m" && len(f) > 3 && f[1] == "conntrack" && f[2] == "--ctstate" && f[3] == "ESTABLISHED,RELATED":
				r.tracked, n = true, 4
			case f[0] == "-m" && len(f) > 3 && f[1] == "owner" && f[2] == "--uid-owner" && f[3] == "0":
				r.root, n = true, 4
			case f[0] == "-s":
				r.src, err = netip.ParsePrefix(f[1])
			case f[0] == "-d":
				r.dst, err = netip.ParsePrefix(f[1])
			case f[0] == "-p" && (f[1] == "tcp" || f[1] == "udp"):
				r.proto = f[1]
			case f[0] == "--dport" && r.proto != "":
				var p uint64
				p, err = strconv.ParseUint(f[1], 10, 16)
				r.dport = uint16(p)
			case f[0] == "-j" && f[1] == "ACCEPT" && len(f) == 2:
				r.verdict = accept
			case f[0] == "-j" && len(f) == 4 && f[1] == "REJECT" && f[2] == "--reject-with" && f[3] == "tcp-reset" && r.proto == "tcp":
				r.verdict, n = reset, 4
			case f[0] == "-j" && len(f) == 4 && f[1] == "REJECT" && f[2] == "--reject-with" && (f[3] == "icmp-admin-prohibited" || f[3] == "icmp6-adm-prohibited"):
				r.verdict, n = prohibit, 4
			default:
				return t, fmt.Errorf("unknown %q in %q", f, line)
			}
			if err != nil {
				return t, fmt.Errorf("%q: %w", line, err)
			}
			f = f[n:]
		}
		t.rules = append(t.rules, r)
	}
	return t, nil
}

// parseNft reads one family's table of the native ruleset back into rules,
// refusing anything else.
func parseNft(in, family string) (table, error) {
	var t table
	addr := map[string]string{"ip": "ip", "ip6": "ip6"}[family]
	head := fmt.Sprintf("table %s openbase {}\ndelete table %s openbase\ntable %s openbase {\n", family, family, family)
	i := strings.Index(in, head)
	if i < 0 {
		return t, fmt.Errorf("no %s table", family)
	}
	body, _, ok := strings.Cut(in[i+len(head):], "\n}\n")
	if !ok {
		return t, fmt.Errorf("unterminated %s table", family)
	}
	output := false
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		switch line {
		case "chain input {", "chain forward {", "}":
			output = false
			continue
		case "chain output {":
			output = true
			continue
		case "type filter hook input priority filter; policy drop;", "type filter hook forward priority filter; policy drop;",
			"type filter hook output priority filter; policy drop;":
			continue
		case "type filter hook output priority filter; policy accept;":
			t.outputAccept = true
			continue
		}
		r := rule{output: output}
		f := strings.Fields(line)
		for len(f) > 0 {
			var err error
			n := 2
			switch {
			case len(f) > 1 && (f[0] == "iifname" && !output || f[0] == "oifname" && output) && f[1] == `"lo"`:
				r.lo = true
			case len(f) > 2 && f[0] == "ct" && f[1] == "state" && f[2] == "established,related":
				r.tracked, n = true, 3
			case len(f) > 2 && f[0] == addr && f[1] == "saddr":
				r.src, err, n = must(netip.ParsePrefix(f[2])), nil, 3
			case len(f) > 2 && f[0] == addr && f[1] == "daddr":
				r.dst, err, n = must(netip.ParsePrefix(f[2])), nil, 3
			case len(f) > 2 && (f[0] == "tcp" || f[0] == "udp") && f[1] == "dport":
				var p uint64
				p, err = strconv.ParseUint(f[2], 10, 16)
				r.proto, r.dport, n = f[0], uint16(p), 3
			case len(f) > 2 && f[0] == "meta" && f[1] == "l4proto" && (f[2] == "tcp" || f[2] == "udp"):
				r.proto, n = f[2], 3
			case len(f) > 2 && f[0] == "meta" && f[1] == "skuid" && f[2] == "0":
				r.root, n = true, 3
			case len(f) == 1 && f[0] == "accept":
				r.verdict, n = accept, 1
			case len(f) == 4 && f[0] == "reject" && f[1] == "with" && f[2] == "tcp" && f[3] == "reset" && r.proto == "tcp":
				r.verdict, n = reset, 4
			case len(f) == 3 && f[0] == "reject" && f[1] == "with" && f[2] == "icmp" && family == "ip",
				len(f) == 3 && f[0] == "reject" && f[1] == "with" && f[2] == "icmpv6" && family == "ip6":
				err = fmt.Errorf("reject without a type")
			case len(f) == 4 && f[0] == "reject" && f[1] == "with" && (f[2] == "icmp" && family == "ip" || f[2] == "icmpv6" && family == "ip6") && f[3] == "admin-prohibited":
				r.verdict, n = prohibit, 4
			default:
				return t, fmt.Errorf("unknown %q in %q", f, line)
			}
			if err != nil {
				return t, fmt.Errorf("%q: %w", line, err)
			}
			f = f[n:]
		}
		t.rules = append(t.rules, r)
	}
	return t, nil
}

func must(p netip.Prefix, err error) netip.Prefix {
	if err != nil {
		return netip.Prefix{}
	}
	return p
}

// agree checks that both forms of a firewall read back as exactly the
// policy's rules, in the same order: the forms cannot allow or refuse
// different things.
func agree(t *testing.T, f firewall) {
	t.Helper()
	p4, p6 := f.tables()
	v4, v6 := f.rules()
	native := f.nftables()
	for _, c := range []struct {
		name   string
		want   table
		render string
		parse  func(string) (table, error)
	}{
		{"iptables v4", p4, v4, parseIptables},
		{"ip6tables", p6, v6, parseIptables},
		{"nft ip", p4, native, func(s string) (table, error) { return parseNft(s, "ip") }},
		{"nft ip6", p6, native, func(s string) (table, error) { return parseNft(s, "ip6") }},
	} {
		got, err := c.parse(c.render)
		if err != nil {
			t.Fatalf("%s: %v\n%s", c.name, err, c.render)
		}
		// INPUT rules come first in both forms; nft groups them by chain.
		want := c.want
		want.rules = append(slices.DeleteFunc(slices.Clone(want.rules), func(r rule) bool { return r.output }),
			slices.DeleteFunc(slices.Clone(want.rules), func(r rule) bool { return !r.output })...)
		if got.outputAccept != want.outputAccept || !slices.Equal(got.rules, want.rules) {
			t.Fatalf("%s holds another policy:\n got %+v\nwant %+v\n%s", c.name, got, want, c.render)
		}
	}
	// The policy's own INPUT rules come before its OUTPUT rules, so the
	// regrouping above does not hide a reordering.
	for _, tb := range []table{p4, p6} {
		if i := slices.IndexFunc(tb.rules, func(r rule) bool { return r.output }); i >= 0 && slices.ContainsFunc(tb.rules[i:], func(r rule) bool { return !r.output }) {
			t.Fatalf("an INPUT rule after an OUTPUT rule: %+v", tb.rules)
		}
	}
}

func TestFirewallFormsAgree(t *testing.T) {
	agree(t, sample)
	agree(t, firewall{controlPort: 8081})
	agree(t, firewall{controlPort: 8081, allow: []netip.Prefix{pfx("10.9.0.0/16")}, dns: []netip.Addr{addr("8.8.8.8"), addr("10.0.0.2")}})
	r := rand.New(rand.NewPCG(1, 2))
	prefix := func() netip.Prefix {
		switch r.IntN(4) {
		case 0:
			return netip.Prefix{}
		case 1:
			a := netip.AddrFrom16([16]byte{0xfd, byte(r.IntN(256)), 15: byte(r.IntN(256))})
			return netip.PrefixFrom(a, 48+r.IntN(81)).Masked()
		default:
			a := netip.AddrFrom4([4]byte{byte(r.IntN(256)), byte(r.IntN(256)), byte(r.IntN(256)), byte(r.IntN(256))})
			return netip.PrefixFrom(a, r.IntN(33)).Masked()
		}
	}
	prefixes := func() []netip.Prefix {
		var out []netip.Prefix
		for range r.IntN(5) {
			out = append(out, prefix())
		}
		return out
	}
	addrs := func() []netip.Addr {
		var out []netip.Addr
		for _, p := range prefixes() {
			out = append(out, p.Addr())
		}
		return out
	}
	for range 500 {
		agree(t, firewall{agentFrom: prefixes(), refuseFirst: addrs(), controlTo: prefixes(), controlPort: uint16(r.IntN(65536)), host: addrs(), allow: prefixes(), dns: addrs()})
	}
}

// What reaches the firewall comes from Docker, DNS and the operator's
// settings. Values that are not plain IPv4 addresses and ranges (zero
// values, IPv6, IPv4-mapped IPv6, zones) never reach the IPv4 rules, and
// nothing renders as text either tool would read as more than one rule.
func TestFirewallHostileValues(t *testing.T) {
	odd := []netip.Prefix{{}, pfx("::ffff:10.0.0.0/104"), pfx("::/0"), netip.PrefixFrom(netip.MustParseAddr("fe80::1%eth0"), 128)}
	oddAddrs := []netip.Addr{{}, addr("::ffff:10.1.2.3"), addr("fe80::1%eth0"), addr("::")}
	oddDNS := append(slices.Clone(oddAddrs), addr("127.0.0.11"), addr("127.0.0.1"), addr("0.0.0.0"))
	f := firewall{agentFrom: odd, refuseFirst: oddAddrs, controlTo: odd, controlPort: 8081, host: oddAddrs, allow: odd, dns: oddDNS}
	base := firewall{controlPort: 8081}
	v4, v6 := f.rules()
	b4, b6 := base.rules()
	if v4 != b4 || v6 != b6 || f.nftables() != base.nftables() {
		t.Fatalf("odd values changed the rules:\n%s\n%s", v4, f.nftables())
	}
	agree(t, f)
	// A zone, the only free text an address carries, has no way in.
	if strings.Contains(f.nftables(), "eth0") || strings.Contains(v4+v6, "eth0") {
		t.Fatal("a zone reached the rules")
	}
}

// matchOutput simulates the OUTPUT chain of t for a non-loopback, untracked
// packet and returns the verdict and the matching rule index (-1 for chain
// policy).
func matchOutput(t table, dst netip.Addr, proto string, dport uint16, uid uint32) (verdict, int) {
	for i, r := range t.rules {
		if !r.output || r.lo || r.tracked {
			continue
		}
		if r.dst.IsValid() && !r.dst.Contains(dst) {
			continue
		}
		if r.proto != "" && r.proto != proto {
			continue
		}
		if r.dport != 0 && r.dport != dport {
			continue
		}
		if r.root && uid != 0 {
			continue
		}
		return r.verdict, i
	}
	if t.outputAccept {
		return accept, -1
	}
	return prohibit, -1
}

// Both forms refuse non-root port 53 after the operator's allow list and
// before the host and private-range refusals, leaving port 53 inside an
// allowed range accepted by an earlier rule, and leaving ports 853 and 443
// untouched.
func TestFirewallDNSRuleOrder(t *testing.T) {
	v4, _ := sample.rules()
	ipTab, err := parseIptables(v4)
	if err != nil {
		t.Fatal(err)
	}
	nftTab, err := parseNft(sample.nftables(), "ip")
	if err != nil {
		t.Fatal(err)
	}
	for _, form := range []struct {
		name string
		tab  table
	}{{"iptables", ipTab}, {"nftables", nftTab}} {
		t.Run(form.name, func(t *testing.T) {
			idx := func(pred func(rule) bool, desc string) int {
				i := slices.IndexFunc(form.tab.rules, pred)
				if i < 0 {
					t.Fatalf("missing rule: %s", desc)
				}
				return i
			}
			rootUDP := idx(func(r rule) bool {
				return r.output && !r.dst.IsValid() && r.proto == "udp" && r.dport == 53 && r.root && r.verdict == accept
			}, "root udp/53 accept")
			rootTCP := idx(func(r rule) bool {
				return r.output && !r.dst.IsValid() && r.proto == "tcp" && r.dport == 53 && r.root && r.verdict == accept
			}, "root tcp/53 accept")
			allowIdx := idx(func(r rule) bool {
				return r.output && r.dst == pfx("10.9.0.0/16") && r.proto == "" && r.dport == 0 && r.verdict == accept
			}, "allow 10.9.0.0/16")
			refuseUDP := idx(func(r rule) bool {
				return r.output && !r.dst.IsValid() && r.proto == "udp" && r.dport == 53 && !r.root && r.verdict == prohibit
			}, "udp/53 prohibit")
			refuseTCP := idx(func(r rule) bool {
				return r.output && !r.dst.IsValid() && r.proto == "tcp" && r.dport == 53 && !r.root && r.verdict == reset
			}, "tcp/53 reset")
			hostIdx := idx(func(r rule) bool {
				return r.output && r.dst == pfx("203.0.113.7/32") && r.verdict == reset
			}, "host refuse")
			privIdx := idx(func(r rule) bool {
				return r.output && r.dst == pfx("10.0.0.0/8") && r.verdict == reset
			}, "private refuse")

			if rootUDP >= allowIdx || rootTCP >= allowIdx || allowIdx >= refuseUDP || allowIdx >= refuseTCP || refuseUDP >= hostIdx || refuseTCP >= hostIdx || hostIdx >= privIdx {
				t.Fatalf("wrong rule order: rootUDP=%d rootTCP=%d allow=%d refuseUDP=%d refuseTCP=%d host=%d priv=%d",
					rootUDP, rootTCP, allowIdx, refuseUDP, refuseTCP, hostIdx, privIdx)
			}
			// Only port 53 is targeted; no rules for DoT (853) or DoH (443).
			for _, r := range form.tab.rules {
				if r.dport == 853 || r.dport == 443 {
					t.Fatalf("unexpected rule for port %d: %+v", r.dport, r)
				}
			}

			for _, tc := range []struct {
				name      string
				dst       string
				proto     string
				dport     uint16
				uid       uint32
				want      verdict
				beforeIdx int // if >= 0, matched rule must precede this index
			}{
				{"browser udp/53 to public resolver", "1.1.1.1", "udp", 53, 10001, prohibit, -1},
				{"browser tcp/53 to public resolver", "1.1.1.1", "tcp", 53, 10001, reset, -1},
				{"root udp/53 to public resolver", "1.1.1.1", "udp", 53, 0, accept, refuseUDP},
				{"root tcp/53 to public resolver", "1.1.1.1", "tcp", 53, 0, accept, refuseTCP},
				{"browser udp/53 inside allow range", "10.9.0.53", "udp", 53, 10001, accept, refuseUDP},
				{"browser tcp/53 inside allow range", "10.9.0.53", "tcp", 53, 10001, accept, refuseTCP},
				{"browser udp/53 to unallowed private resolver", "10.0.0.53", "udp", 53, 10001, prohibit, -1},
				{"browser tcp/53 to unallowed private resolver", "10.0.0.53", "tcp", 53, 10001, reset, -1},
				{"browser tcp/853 to public resolver stays open", "1.1.1.1", "tcp", 853, 10001, accept, -1},
				{"browser tcp/443 to public resolver stays open", "1.1.1.1", "tcp", 443, 10001, accept, -1},
			} {
				got, hit := matchOutput(form.tab, addr(tc.dst), tc.proto, tc.dport, tc.uid)
				if got != tc.want {
					t.Errorf("%s: verdict %v (rule %d), want %v", tc.name, got, hit, tc.want)
				}
				if tc.beforeIdx >= 0 && (hit < 0 || hit >= tc.beforeIdx) {
					t.Errorf("%s: matched rule %d, want an earlier rule than %d", tc.name, hit, tc.beforeIdx)
				}
			}
		})
	}
}

// On a network without Docker's embedded resolver, non-loopback IPv4 resolvers
// from /etc/resolv.conf stay reachable on port 53 only (never other ports on a
// private resolver, and never port 53 to any other resolver).
func TestFirewallDefaultBridgeDNSRules(t *testing.T) {
	f := sample
	f.dns = []netip.Addr{addr("8.8.8.8"), addr("10.0.0.2"), addr("127.0.0.11"), addr("0.0.0.0"), addr("2001:4860:4860::8888")}
	agree(t, f)
	v4, _ := f.rules()
	ipTab, err := parseIptables(v4)
	if err != nil {
		t.Fatal(err)
	}
	nftTab, err := parseNft(f.nftables(), "ip")
	if err != nil {
		t.Fatal(err)
	}
	for _, form := range []struct {
		name string
		tab  table
	}{{"iptables", ipTab}, {"nftables", nftTab}} {
		t.Run(form.name, func(t *testing.T) {
			refuseUDP := slices.IndexFunc(form.tab.rules, func(r rule) bool {
				return r.output && !r.dst.IsValid() && r.proto == "udp" && r.dport == 53 && !r.root && r.verdict == prohibit
			})
			for _, tc := range []struct {
				name      string
				dst       string
				proto     string
				dport     uint16
				want      verdict
				beforeIdx int
			}{
				{"configured public resolver udp/53", "8.8.8.8", "udp", 53, accept, refuseUDP},
				{"configured public resolver tcp/53", "8.8.8.8", "tcp", 53, accept, refuseUDP},
				{"configured private resolver udp/53", "10.0.0.2", "udp", 53, accept, refuseUDP},
				{"configured private resolver tcp/53", "10.0.0.2", "tcp", 53, accept, refuseUDP},
				{"configured private resolver other port refused", "10.0.0.2", "tcp", 80, reset, -1},
				{"unconfigured public resolver udp/53 refused", "1.1.1.1", "udp", 53, prohibit, -1},
				{"unconfigured public resolver tcp/53 refused", "1.1.1.1", "tcp", 53, reset, -1},
			} {
				got, hit := matchOutput(form.tab, addr(tc.dst), tc.proto, tc.dport, 10001)
				if got != tc.want {
					t.Errorf("%s: verdict %v (rule %d), want %v", tc.name, got, hit, tc.want)
				}
				if tc.beforeIdx >= 0 && (hit < 0 || hit >= tc.beforeIdx) {
					t.Errorf("%s: matched rule %d, want < %d", tc.name, hit, tc.beforeIdx)
				}
			}
		})
	}
}
