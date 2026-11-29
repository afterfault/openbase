// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package upstream is the session proxy's interface to what carries a
// session's outbound connections: a bring-your-own http, https or socks5
// proxy, or another transport (an exit app on the person's own network)
// that registers a URL scheme. The agent's proxy (internal/agent) admits a
// destination against the session's policy first and only then asks the
// route's Dialer for a byte stream to it. The stream carries Chromium's own
// bytes end to end: the TLS handshake a site sees is Chromium's, whatever
// carries it.
//
// A transport registers itself from an init function:
//
//	func init() { upstream.Register("exit", "443", newExitDialer) }
//
// and the control plane then accepts proxies whose server is exit://...
package upstream

import (
	"context"
	"errors"
	"net"
	"net/url"
	"sort"
	"sync"
)

// Dialer opens a stream to addr (host:port) through the upstream. Names are
// resolved by the upstream, never by the agent, so DNS follows the exit.
type Dialer interface {
	DialContext(ctx context.Context, addr string) (net.Conn, error)
}

// Network is how a Dialer reaches its upstream from inside the sandbox.
// The agent supplies it: Dial applies the destination checks (an
// untrusted, client-supplied proxy may not sit on a private address) and
// counts the bytes the session sends through upstreams.
type Network interface {
	Dial(ctx context.Context, addr string) (net.Conn, error)
}

// Factory builds the Dialer for one proxy route. server carries the
// route's credentials as its user info.
type Factory func(server *url.URL, network Network) (Dialer, error)

type scheme struct {
	port string
	make Factory
}

var (
	mu      sync.RWMutex
	schemes = map[string]scheme{}
)

// Register makes scheme usable as a proxy server URL scheme. defaultPort is
// used when the URL names none. Registering a scheme twice panics.
func Register(name, defaultPort string, f Factory) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := schemes[name]; dup {
		panic("upstream: scheme registered twice: " + name)
	}
	schemes[name] = scheme{port: defaultPort, make: f}
}

// Supported reports whether name is a registered scheme.
func Supported(name string) bool {
	mu.RLock()
	defer mu.RUnlock()
	_, ok := schemes[name]
	return ok
}

// Schemes lists the registered schemes, sorted.
func Schemes() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(schemes))
	for k := range schemes {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ErrScheme means a proxy URL names a scheme nothing registered.
var ErrScheme = errors.New("unsupported proxy scheme")

// New builds the Dialer for server.
func New(server *url.URL, network Network) (Dialer, error) {
	mu.RLock()
	s, ok := schemes[server.Scheme]
	mu.RUnlock()
	if !ok {
		return nil, ErrScheme
	}
	return s.make(server, network)
}

// Address is the host:port of server, with the scheme's default port when
// the URL names none.
func Address(server *url.URL) string {
	port := server.Port()
	if port == "" {
		mu.RLock()
		port = schemes[server.Scheme].port
		mu.RUnlock()
	}
	return net.JoinHostPort(server.Hostname(), port)
}
