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
// passes in contract.EnvFirewallV4 and EnvFirewallV6, then writes
// contract.FirewallMarker. The session's own processes have no capabilities,
// so they cannot change the rules afterwards.
func Firewall(stderr io.Writer) int {
	for _, t := range []struct {
		env  string
		bins []string
	}{
		{contract.EnvFirewallV4, []string{"iptables-nft-restore", "iptables-restore"}},
		{contract.EnvFirewallV6, []string{"ip6tables-nft-restore", "ip6tables-restore"}},
	} {
		rules := os.Getenv(t.env)
		if strings.TrimSpace(rules) == "" {
			_, _ = fmt.Fprintf(stderr, "%s is empty\n", t.env)
			return 1
		}
		var prog safeexec.Program
		for _, b := range t.bins {
			// Only the system folders are searched, never PATH.
			if p, err := safeexec.Fixed(b); err == nil {
				prog = p
				break
			}
		}
		if prog.IsZero() {
			_, _ = fmt.Fprintf(stderr, "%s is not installed in the browser image\n", t.bins[0])
			return 1
		}
		bin := prog.Path()
		cmd := prog.Command(context.Background())
		cmd.Stdin = strings.NewReader(rules)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Run(); err != nil {
			_, _ = fmt.Fprintf(stderr, "%s: %v: %s\n", bin, err, strings.TrimSpace(out.String()))
			return 1
		}
	}
	if err := safefile.WriteAtomic(contract.FirewallMarker, []byte("loaded\n"), 0o644); err != nil {
		_, _ = fmt.Fprintf(stderr, "write firewall marker: %v\n", err)
		return 1
	}
	return 0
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
