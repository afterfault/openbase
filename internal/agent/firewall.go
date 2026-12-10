// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/safeexec"
	"github.com/afterfault/openbase/internal/safefile"
)

// Firewall is "openbase-agent firewall": the Docker runtime runs it as root
// in a new sandbox (docker exec --privileged) to load the netfilter rules it
// passes in contract.EnvFirewallV4 and EnvFirewallV6 (or EnvFirewallNft),
// then writes contract.FirewallMarker. The session's own processes have no
// capabilities, so they cannot change the rules afterwards.
func Firewall(stderr io.Writer) int {
	if err := loadFirewall(os.Getenv, runFirewallTool); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if err := safefile.WriteAtomic(contract.FirewallMarker, []byte("loaded\n"), 0o644); err != nil {
		_, _ = fmt.Fprintf(stderr, "write firewall marker: %v\n", err)
		return 1
	}
	return 0
}

// firewallKernelNeeds names what a kernel needs for either form of the
// firewall, for the error when neither loads.
const firewallKernelNeeds = "the sandbox firewall needs a kernel with nf_tables (CONFIG_NF_TABLES) and either " +
	"the iptables owner match (CONFIG_NFT_COMPAT, CONFIG_NETFILTER_XT_MATCH_OWNER) or native nftables with " +
	"connection tracking and reject (CONFIG_NF_TABLES_IPV4, CONFIG_NF_TABLES_IPV6, CONFIG_NFT_CT, CONFIG_NFT_REJECT), " +
	"and a browser image with iptables and nft"

// loadFirewall loads the IPv4 and IPv6 iptables input as before. When the
// IPv4 input does not load (iptables-restore commits a table whole or not at
// all, so nothing of it is in place), it loads the same policy from the
// nftables ruleset instead, in one transaction. A kernel without the iptables
// owner match takes this path: nftables matches the socket's owner without
// that extension. If neither loads, the error says why each failed; nothing
// is weakened to make it load.
func loadFirewall(getenv func(string) string, run func(bins, args []string, input string) error) error {
	v4, v6 := getenv(contract.EnvFirewallV4), getenv(contract.EnvFirewallV6)
	for _, e := range []struct{ name, value string }{{contract.EnvFirewallV4, v4}, {contract.EnvFirewallV6, v6}} {
		if strings.TrimSpace(e.value) == "" {
			return fmt.Errorf("%s is empty", e.name)
		}
	}
	err := run([]string{"iptables-nft-restore", "iptables-restore"}, nil, v4)
	if err == nil {
		return run([]string{"ip6tables-nft-restore", "ip6tables-restore"}, nil, v6)
	}
	native := getenv(contract.EnvFirewallNft)
	if strings.TrimSpace(native) == "" {
		return err
	}
	nerr := run([]string{"nft"}, []string{"-f", "-"}, native)
	if nerr == nil {
		return nil
	}
	return fmt.Errorf("%s; %w; %w", firewallKernelNeeds, err, nerr)
}

// runFirewallTool runs the first of bins that is installed, with args and
// input on stdin.
func runFirewallTool(bins, args []string, input string) error {
	var prog safeexec.Program
	for _, b := range bins {
		// Only the system folders are searched, never PATH.
		if p, err := safeexec.Fixed(b); err == nil {
			prog = p
			break
		}
	}
	if prog.IsZero() {
		return fmt.Errorf("%s is not installed in the browser image", bins[0])
	}
	cmd := prog.Command(context.Background(), args...)
	cmd.Stdin = strings.NewReader(input)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w: %s", prog.Path(), err, strings.TrimSpace(out.String()))
	}
	return nil
}

// HostAddresses is "openbase-agent host-addresses": run in a short-lived
// container on the host's network, it prints the host's interface addresses
// as a JSON array, so a control plane in a container can keep sandboxes off
// the host's own addresses.
func HostAddresses(stdout, stderr io.Writer) int {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "list interface addresses: %v\n", err)
		return 1
	}
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			out = append(out, ipn.IP.String())
		}
	}
	if err := json.NewEncoder(stdout).Encode(out); err != nil {
		return 1
	}
	return 0
}

// waitFirewall waits for the runtime to load the sandbox firewall: nothing
// that opens a connection may start before it.
func waitFirewall(ctx context.Context, marker string, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		if _, err := os.Stat(marker); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.New("the sandbox firewall was not loaded in time")
		case <-time.After(20 * time.Millisecond):
		}
	}
}
