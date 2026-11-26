// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package netguard

import (
	"context"
	"errors"
	"net/netip"
	"testing"
)

func TestDenied(t *testing.T) {
	g, err := New([]string{"10.1.0.0/16"})
	if err != nil {
		t.Fatal(err)
	}
	for addr, denied := range map[string]bool{
		"127.0.0.1": true, "169.254.169.254": true, "10.0.0.5": true, "10.1.2.3": false, "172.17.0.1": true,
		"192.168.1.1": true, "100.64.0.1": true, "::1": true, "fd00::1": true, "fe80::1": true, "::ffff:127.0.0.1": true,
		"93.184.216.34": false, "2606:4700::1111": false,
		// IPv6 forms that embed an IPv4 address: IPv4-compatible, 6to4, Teredo.
		"::10.0.0.1": true, "::169.254.169.254": true, "2002:a00:1::1": true, "2002:5db8:d822::1": true, "2001:0:4136:e378:8000:63bf:3fff:fdd2": true,
		"2001:4860:4860::8888": false,
	} {
		if got := g.Denied(netip.MustParseAddr(addr)); got != denied {
			t.Errorf("Denied(%s) = %v, want %v", addr, got, denied)
		}
	}
	if _, err := New([]string{"nope"}); err == nil {
		t.Fatal("invalid range accepted")
	}
}

func TestResolveFiltersRebinding(t *testing.T) {
	g, _ := New(nil)
	g.Lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("169.254.169.254")}, nil
	}
	if _, err := g.Resolve(t.Context(), "evil.example"); !errors.Is(err, ErrDenied) {
		t.Fatalf("Resolve = %v, want ErrDenied", err)
	}
	if _, err := g.DialContext(t.Context(), "tcp", "evil.example:80"); !errors.Is(err, ErrDenied) {
		t.Fatalf("DialContext = %v, want ErrDenied", err)
	}
	g.Lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("93.184.216.34")}, nil
	}
	ips, err := g.Resolve(t.Context(), "mixed.example")
	if err != nil || len(ips) != 1 || ips[0].String() != "93.184.216.34" {
		t.Fatalf("Resolve = %v, %v", ips, err)
	}
}
