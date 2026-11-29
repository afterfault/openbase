// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	updial "github.com/afterfault/openbase/internal/upstream"
)

// recording keeps every byte written through a connection.
type recording struct {
	net.Conn
	mu  sync.Mutex
	out bytes.Buffer
}

func (r *recording) Write(p []byte) (int, error) {
	r.mu.Lock()
	r.out.Write(p)
	r.mu.Unlock()
	return r.Conn.Write(p)
}

// captureOrigin accepts one connection and returns what it received in the
// first second, without ever answering.
func captureOrigin(t *testing.T) (string, <-chan []byte) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan []byte, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close() //nolint:errcheck // test
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		b, _ := io.ReadAll(c)
		got <- b
	}()
	return ln.Addr().String(), got
}

// helloThrough sends a TLS ClientHello through the proxy's CONNECT tunnel to
// addr and returns the bytes the client wrote after the tunnel opened.
func helloThrough(t *testing.T, proxy *url.URL, addr string) []byte {
	t.Helper()
	c, err := net.Dial("tcp", proxy.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close() //nolint:errcheck // test
	_, _ = io.WriteString(c, "CONNECT "+addr+" HTTP/1.1\r\nHost: "+addr+"\r\n\r\n")
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	defer resp.Body.Close() //nolint:errcheck // test
	rec := &recording{Conn: c}
	tc := tls.Client(rec, &tls.Config{ServerName: "shop.example", MinVersion: tls.VersionTLS12})
	_ = tc.SetDeadline(time.Now().Add(1500 * time.Millisecond))
	_ = tc.Handshake() // nothing answers it; only the ClientHello matters
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return bytes.Clone(rec.out.Bytes())
}

// A stealth session on a bandwidth diet relays the browser's own TLS
// handshake byte for byte: the diet never terminates TLS, so the site sees
// Chromium's ClientHello, not the interceptor's copy of it.
func TestStealthDietRelaysClientHelloUntouched(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stealth bool
	}{{"stealth", true}, {"automation", false}} {
		t.Run(tc.name, func(t *testing.T) {
			addr, got := captureOrigin(t)
			_, proxy, _ := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent, Stealth: tc.stealth})
			sent := helloThrough(t, proxy, addr)
			var seen []byte
			select {
			case seen = <-got:
			case <-time.After(3 * time.Second):
			}
			same := len(sent) > 0 && bytes.Equal(seen, sent)
			if tc.stealth && !same {
				t.Fatalf("the origin saw %d bytes, not the browser's %d-byte ClientHello", len(seen), len(sent))
			}
			if !tc.stealth && same {
				t.Fatal("without stealth the diet should have intercepted the tunnel")
			}
		})
	}
}

// A stealth session's diet relays plain http without rewriting the request
// (no diet refusal, so the page's own request reaches the origin).
func TestStealthDietPlainHTTPPassesThrough(t *testing.T) {
	origin := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "font bytes") }), ReadHeaderTimeout: time.Second}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = origin.Serve(ln) }()
	t.Cleanup(func() { _ = origin.Close() })
	_, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent, Stealth: true})
	if g := fetch(dietClient(proxy, pool), "http://"+ln.Addr().String()+"/a.woff2", "font"); g.status != 200 || g.diet != "" || g.n != 10 {
		t.Fatalf("stealth plain font: %+v", g)
	}
}

// exitDialer stands in for a transport that registers its own scheme (the
// home exit): it records the destination and connects to it.
type exitDialer struct{ seen chan string }

func (d exitDialer) DialContext(ctx context.Context, addr string) (net.Conn, error) {
	d.seen <- addr
	var nd net.Dialer
	return nd.DialContext(ctx, "tcp", addr)
}

var exitSeen = make(chan string, 8)

func init() {
	updial.Register("testexit", "443", func(*url.URL, updial.Network) (updial.Dialer, error) {
		return exitDialer{seen: exitSeen}, nil
	})
}

// A transport that registered a scheme carries a route's connections: the
// proxy admits the destination and hands the Dialer the host:port, which
// the transport resolves.
func TestEgressRegisteredUpstreamScheme(t *testing.T) {
	origin := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "via exit") }), ReadHeaderTimeout: time.Second}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = origin.Serve(ln) }()
	t.Cleanup(func() { _ = origin.Close() })
	e, err := newEgress(&contract.Egress{Routes: []contract.ProxyRoute{{Server: "testexit://home.example", Trusted: true}}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := proxyClient(t, e).Get("http://" + ln.Addr().String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(b) != "via exit" {
		t.Fatalf("got %q", b)
	}
	if got := <-exitSeen; got != ln.Addr().String() {
		t.Fatalf("exit dialed %q", got)
	}
	if _, err := newEgress(&contract.Egress{Routes: []contract.ProxyRoute{{Server: "nosuch://x"}}}); err == nil || !strings.Contains(err.Error(), "invalid proxy server") {
		t.Fatalf("an unregistered scheme was accepted: %v", err)
	}
}
