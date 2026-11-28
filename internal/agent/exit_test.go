// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/exitdial"
)

// fakeExit is an upstream standing in for a home exit.
type fakeExit struct {
	mu    sync.Mutex
	addrs []string
	dial  func(ctx context.Context, addr string) (net.Conn, error)
}

func (f *fakeExit) Dial(ctx context.Context, addr string) (net.Conn, error) {
	f.mu.Lock()
	f.addrs = append(f.addrs, addr)
	f.mu.Unlock()
	return f.dial(ctx, addr)
}

// A session with a home exit never connects from the sandbox: when the exit
// cannot carry a connection, the connection fails with the exit's reason.
func TestEgressExitFailsClosed(t *testing.T) {
	var hits atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "from the server's address")
	}))
	defer target.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(target.URL, "http://"))

	// Allow loopback and resolve every name to it, so that a direct dial
	// would reach target.
	e, err := newEgress(&contract.Egress{Exit: "home", Allow: []string{"127.0.0.0/8"}})
	if err != nil {
		t.Fatal(err)
	}
	e.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	var mu sync.Mutex
	var seen []contract.NavigationViolation
	e.report = func(v contract.NavigationViolation) {
		mu.Lock()
		seen = append(seen, v)
		mu.Unlock()
	}
	c := proxyClient(t, e)
	u := "http://site.example:" + port + "/"

	// No exit in this agent at all.
	res, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadGateway || !strings.Contains(string(b), "home exit home is unavailable") {
		t.Fatalf("without an exit: %d %q", res.StatusCode, b)
	}

	// The exit refuses: its message reaches the page.
	x := &fakeExit{dial: func(context.Context, string) (net.Conn, error) {
		return nil, &exitdial.DialError{Status: 503, Message: `home exit "home" is offline`}
	}}
	e.exitUp = x
	res, err = c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadGateway || !strings.Contains(string(b), `home exit "home" is offline`) {
		t.Fatalf("exit offline: %d %q", res.StatusCode, b)
	}
	// CONNECT (https) fails the same way.
	conn, err := net.Dial("tcp", strings.TrimPrefix(proxyAddr(t, e), "http://"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(conn, "CONNECT site.example:"+port+" HTTP/1.1\r\nHost: site.example:"+port+"\r\n\r\n")
	line := make([]byte, 12)
	_, _ = io.ReadFull(conn, line)
	_ = conn.Close()
	if !strings.HasPrefix(string(line), "HTTP/1.1 502") {
		t.Fatalf("CONNECT through an offline exit: %q", line)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("%d requests left from the server's address", n)
	}
	x.mu.Lock()
	addrs := append([]string(nil), x.addrs...)
	x.mu.Unlock()
	if len(addrs) == 0 || addrs[0] != "site.example:"+port {
		t.Fatalf("the exit was asked for %v; names go to the exit unresolved", addrs)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 3 || seen[0].Kind != contract.ViolationExit || seen[1].Rule != `home exit "home" is offline` {
		t.Fatalf("violations %+v", seen)
	}
}

func proxyAddr(t *testing.T, e *egress) string {
	t.Helper()
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestEgressExitCarries(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "via exit") }))
	defer target.Close()
	e, err := newEgress(&contract.Egress{Exit: "home"})
	if err != nil {
		t.Fatal(err)
	}
	origin := strings.TrimPrefix(target.URL, "http://")
	x := &fakeExit{dial: func(ctx context.Context, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", origin)
	}}
	e.exitUp = x
	c := proxyClient(t, e)
	res, err := c.Get("http://site.example/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if string(b) != "via exit" {
		t.Fatalf("%d %q", res.StatusCode, b)
	}
	if e.all.Load() == 0 {
		t.Fatal("bytes through the exit were not counted")
	}
	// Private literals are refused before the exit is asked.
	x.mu.Lock()
	x.addrs = nil
	x.mu.Unlock()
	for _, u := range []string{"http://10.0.0.1/", "http://[::1]/", "http://169.254.169.254/", "http://localhost/", "http://app.localhost/"} {
		if code := status(t, c, u); code != http.StatusForbidden {
			t.Errorf("%s: %d", u, code)
		}
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.addrs) != 0 {
		t.Fatalf("the exit was asked for %v", x.addrs)
	}
}

func TestEgressExitSettings(t *testing.T) {
	if _, err := newEgress(&contract.Egress{Exit: "home", Routes: []contract.ProxyRoute{{Server: "http://proxy.example:8080"}}}); err == nil {
		t.Fatal("an exit with proxies was accepted")
	}
	var x *exitError
	if !errors.As(error(&exitError{msg: "m"}), &x) {
		t.Fatal()
	}
}
