// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package exit

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// A name whose IPv6 answers come first, on a home with no IPv6 route: the
// connection reaches the IPv4 answer in well under a dial timeout, and the
// attempts still waiting on IPv6 are given up.
func TestDialSkipsDeadFamily(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() //nolint:errcheck // test
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	allow := []netip.Prefix{netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("127.0.0.1/32")}
	g, err := newGuard([]int{port}, allow, func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("2001:db8::2"), netip.MustParseAddr("127.0.0.1")}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var hung, gaveUp atomic.Int32
	g.dialAddr = func(ctx context.Context, a string) (net.Conn, error) {
		if netip.MustParseAddrPort(a).Addr().Is6() {
			hung.Add(1)
			<-ctx.Done() // no route: nothing ever answers
			gaveUp.Add(1)
			return nil, ctx.Err()
		}
		var d net.Dialer
		return d.DialContext(ctx, "tcp", a)
	}
	start := time.Now()
	c, err := g.dial(t.Context(), "site.test:"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_ = c.Close()
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("dial took %s: it waited on the dead family", took)
	}
	deadline := time.Now().Add(2 * time.Second)
	for gaveUp.Load() < hung.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if hung.Load() == 0 || gaveUp.Load() != hung.Load() {
		t.Fatalf("IPv6 attempts: %d started, %d given up", hung.Load(), gaveUp.Load())
	}
}

func TestDialAllFail(t *testing.T) {
	allow := []netip.Prefix{netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("192.0.2.0/24")}
	g, _ := newGuard([]int{443}, allow, func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("192.0.2.1")}, nil
	}, nil)
	var tried atomic.Int32
	g.dialAddr = func(context.Context, string) (net.Conn, error) {
		tried.Add(1)
		return nil, errors.New("connection refused")
	}
	_, err := g.dial(t.Context(), "site.test:443")
	var r errRefused
	if !errors.As(err, &r) || r.reason != reasonUnreachable || tried.Load() != 2 {
		t.Fatalf("err %v, tried %d", err, tried.Load())
	}
}

func TestInterleave(t *testing.T) {
	ap := func(s string) netip.AddrPort { return netip.AddrPortFrom(netip.MustParseAddr(s), 443) }
	got := interleave([]netip.AddrPort{ap("2001:db8::1"), ap("2001:db8::2"), ap("192.0.2.1"), ap("192.0.2.2"), ap("192.0.2.3")})
	want := []string{"2001:db8::1", "192.0.2.1", "2001:db8::2", "192.0.2.2", "192.0.2.3"}
	for i, a := range got {
		if a.Addr().String() != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	got = interleave([]netip.AddrPort{ap("192.0.2.1"), ap("2001:db8::1")})
	if got[0].Addr().String() != "192.0.2.1" {
		t.Fatalf("first family not kept: %v", got)
	}
}
