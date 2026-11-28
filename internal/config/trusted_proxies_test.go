// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"net/netip"
	"slices"
	"testing"
)

func TestTrustedProxies(t *testing.T) {
	t.Setenv("OPENBASE_TRUSTED_PROXIES", "10.0.0.5, 172.18.0.0/16,fd00::1/64")
	var c Config
	if err := egressSettings(&c); err != nil {
		t.Fatal(err)
	}
	want := []netip.Prefix{netip.MustParsePrefix("10.0.0.5/32"), netip.MustParsePrefix("172.18.0.0/16"), netip.MustParsePrefix("fd00::/64")}
	if !slices.Equal(c.TrustedProxies, want) || c.TrustedProxyHeader != "X-Forwarded-For" {
		t.Fatalf("%v %q", c.TrustedProxies, c.TrustedProxyHeader)
	}
	t.Setenv("OPENBASE_TRUSTED_PROXY_HEADER", "X-Real-IP")
	if err := egressSettings(&Config{}); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]string{"OPENBASE_TRUSTED_PROXIES": "not-an-ip", "OPENBASE_TRUSTED_PROXY_HEADER": "X Real: IP"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, v)
			if err := egressSettings(&Config{}); err == nil {
				t.Fatalf("%s=%q accepted", name, v)
			}
		})
	}
}
