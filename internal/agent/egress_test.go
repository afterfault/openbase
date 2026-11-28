// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

func proxyClient(t *testing.T, e *egress) *http.Client {
	t.Helper()
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}}
}

func status(t *testing.T, c *http.Client, target string) int {
	t.Helper()
	resp, err := c.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestEgressDeniesPrivateRanges(t *testing.T) {
	e, err := newEgress(&contract.Egress{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "172.17.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "::1", "fd00::1", "fe80::1", "::ffff:127.0.0.1", "0.0.0.0"} {
		if !e.denied(netip.MustParseAddr(s)) {
			t.Errorf("%s should be denied", s)
		}
	}
	for _, s := range []string{"93.184.215.14", "1.1.1.1", "2606:4700::1111"} {
		if e.denied(netip.MustParseAddr(s)) {
			t.Errorf("%s should be allowed", s)
		}
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "secret") }))
	defer target.Close()
	resp, err := proxyClient(t, e).Get(target.URL)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("loopback target reachable: %v %v", resp, err)
	}
	_ = resp.Body.Close()
	// A name that resolves to a private address is refused too.
	e.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(target.URL, "http://"))
	if code := status(t, proxyClient(t, e), "http://rebind.example:"+port); code != http.StatusForbidden {
		t.Fatalf("rebinding name reached loopback: %d", code)
	}
}

func TestEgressAllowRangeAndDomains(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "hello "+r.Host) }))
	defer target.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(target.URL, "http://"))
	e, err := newEgress(&contract.Egress{Allow: []string{"127.0.0.0/8"}, AllowedDomains: []string{"example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	e.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	c := proxyClient(t, e)
	resp, err := c.Get("http://www.example.com:" + port + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(string(b), "hello") {
		t.Fatalf("allowed request failed: %d %s", resp.StatusCode, b)
	}
	if code := status(t, c, "http://other.org:"+port+"/"); code != http.StatusForbidden {
		t.Fatalf("host outside allowedDomains was reachable: %d", code)
	}
}

// fakeUpstream is an HTTP CONNECT proxy that checks Basic credentials.
func fakeUpstream(t *testing.T, seen chan<- string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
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
			go func() {
				defer c.Close() //nolint:errcheck // test
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				seen <- req.Method + " " + req.Host + " " + req.Header.Get("Proxy-Authorization")
				target, err := net.Dial("tcp", req.Host)
				if err != nil {
					_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
					return
				}
				defer target.Close() //nolint:errcheck // test
				_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
				go func() { _, _ = io.Copy(target, br) }()
				_, _ = io.Copy(c, target)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestEgressRoutesThroughUpstream(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "via upstream") }))
	defer target.Close()
	seen := make(chan string, 4)
	up := fakeUpstream(t, seen)
	// The upstream is trusted (an operator pool) so it may be on loopback; the
	// target is loopback too but the upstream, not the agent, resolves it.
	e, err := newEgress(&contract.Egress{Routes: []contract.ProxyRoute{{Server: "http://" + up, Username: "u", Password: "p", DomainPattern: `127.0.0.1`, Trusted: true}}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := proxyClient(t, e).Get(target.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(b) != "via upstream" {
		t.Fatalf("got %d %q", resp.StatusCode, b)
	}
	if got := <-seen; !strings.HasPrefix(got, "CONNECT 127.0.0.1:") || !strings.HasSuffix(got, "Basic dTpw") {
		t.Fatalf("upstream saw %q", got)
	}
	if e.bytes.Load() == 0 {
		t.Fatal("upstream bytes were not counted")
	}
	// An untrusted (client-supplied) upstream on a private address is refused.
	e2, _ := newEgress(&contract.Egress{Routes: []contract.ProxyRoute{{Server: "http://" + up}}})
	if code := status(t, proxyClient(t, e2), target.URL); code != http.StatusForbidden {
		t.Fatalf("private client-supplied upstream was used: %d", code)
	}
}
