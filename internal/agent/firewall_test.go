// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

// fakeTools records the firewall tools loadFirewall runs and fails the ones
// named in fail with their own output.
type fakeTools struct {
	fail  map[string]string
	calls []string
	input []string
}

func (f *fakeTools) run(bins, args []string, input string) error {
	name := strings.Join(append([]string{bins[0]}, args...), " ")
	f.calls = append(f.calls, name)
	f.input = append(f.input, input)
	if out, ok := f.fail[bins[0]]; ok {
		return errors.New(bins[0] + ": exit status 4: " + out)
	}
	return nil
}

func env(v4, v6, nft string) func(string) string {
	return func(k string) string {
		return map[string]string{contract.EnvFirewallV4: v4, contract.EnvFirewallV6: v6, contract.EnvFirewallNft: nft}[k]
	}
}

const ownerMissing = "Warning: Extension owner revision 0 not supported, missing kernel module?"

func TestLoadFirewallChoice(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fail    map[string]string
		nft     string
		calls   []string
		wantErr string
	}{
		{name: "iptables loads, nft is never run", nft: "table ip openbase {}",
			calls: []string{"iptables-nft-restore", "ip6tables-nft-restore"}},
		{name: "no owner match: the native ruleset instead, and no ip6tables",
			fail: map[string]string{"iptables-nft-restore": ownerMissing}, nft: "table ip openbase {}",
			calls: []string{"iptables-nft-restore", "nft -f -"}},
		{name: "no native ruleset from an older control plane: the iptables error as before",
			fail: map[string]string{"iptables-nft-restore": ownerMissing}, nft: " \n",
			calls: []string{"iptables-nft-restore"}, wantErr: ownerMissing},
		{name: "IPv6 fails after IPv4 loaded: an error, never a mix of the two forms",
			fail: map[string]string{"ip6tables-nft-restore": "ip6tables broken"}, nft: "table ip openbase {}",
			calls: []string{"iptables-nft-restore", "ip6tables-nft-restore"}, wantErr: "ip6tables broken"},
		{name: "neither loads: fail closed, naming both errors and the kernel options",
			fail: map[string]string{"iptables-nft-restore": ownerMissing, "nft": "Error: Could not process rule: No such file or directory"},
			nft:  "table ip openbase {}", calls: []string{"iptables-nft-restore", "nft -f -"},
			wantErr: "CONFIG_NETFILTER_XT_MATCH_OWNER"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools := &fakeTools{fail: tc.fail}
			err := loadFirewall(env("v4 rules", "v6 rules", tc.nft), tools.run)
			if !slices.Equal(tools.calls, tc.calls) {
				t.Fatalf("ran %q, want %q", tools.calls, tc.calls)
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("error %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %v, want it to name %q", err, tc.wantErr)
			}
		})
	}
}

// The native ruleset goes to nft exactly as the runtime rendered it.
func TestLoadFirewallPassesNativeRuleset(t *testing.T) {
	tools := &fakeTools{fail: map[string]string{"iptables-nft-restore": ownerMissing}}
	native := "table ip openbase {}\ndelete table ip openbase\n"
	if err := loadFirewall(env("v4 rules", "v6 rules", native), tools.run); err != nil {
		t.Fatal(err)
	}
	if got := tools.input[len(tools.input)-1]; got != native {
		t.Fatalf("nft got %q", got)
	}
}

// The message for a kernel with neither mechanism says what is missing and
// how to get it, and carries both tools' own output.
func TestLoadFirewallNeitherMessage(t *testing.T) {
	nftOut := "Error: Could not process rule: No such file or directory"
	tools := &fakeTools{fail: map[string]string{"iptables-nft-restore": ownerMissing, "nft": nftOut}}
	err := loadFirewall(env("v4", "v6", "table ip openbase {}"), tools.run)
	if err == nil {
		t.Fatal("loaded with neither mechanism")
	}
	for _, want := range []string{"CONFIG_NETFILTER_XT_MATCH_OWNER", "CONFIG_NF_TABLES_IPV4", "CONFIG_NFT_CT", "CONFIG_NFT_REJECT", ownerMissing, nftOut} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not name %q: %v", want, err)
		}
	}
}

// Empty or blank input loads nothing and runs nothing: a sandbox must not
// start with half a firewall.
func TestLoadFirewallEmptyInput(t *testing.T) {
	for _, e := range []func(string) string{env("", "v6", "nft"), env("v4", " \t\n", "nft"), env("", "", "table ip openbase {}")} {
		tools := &fakeTools{}
		if err := loadFirewall(e, tools.run); err == nil || len(tools.calls) != 0 {
			t.Fatalf("err %v, ran %q", err, tools.calls)
		}
	}
}
