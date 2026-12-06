// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/config"
)

// selfClient is the HTTP client for tools that call this server's own API
// and session gateway (verify_run). PublicURL and ConnectURL are the server
// as clients outside see it: a published port other than the listen port, a
// TLS proxy or a name that resolves only outside may stand in between, so
// from inside the server process they can reach nothing. Requests for those
// hosts go to the listen address over plain HTTP instead. The URL, its
// signing key and the Host header stay as they were, so what the server
// answers, and what a proof shows, is the same as for an outside client.
func selfClient(cfg config.Config) *http.Client {
	public := map[string]bool{}
	for _, raw := range []string{cfg.PublicURL, cfg.ConnectURL} {
		if u, err := url.Parse(raw); err == nil && u.Host != "" {
			public[hostPort(u)] = true
		}
	}
	return &http.Client{Timeout: 2 * time.Minute, Transport: &selfTransport{
		base: http.DefaultTransport.(*http.Transport).Clone(), public: public, listen: dialable(cfg.ListenAddr)}}
}

type selfTransport struct {
	base   http.RoundTripper
	public map[string]bool
	listen string
}

func (t *selfTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.listen == "" || !t.public[hostPort(r.URL)] {
		return t.base.RoundTrip(r)
	}
	r2 := r.Clone(r.Context())
	if r2.Host == "" {
		r2.Host = r.URL.Host
	}
	r2.URL.Scheme, r2.URL.Host = "http", t.listen
	return t.base.RoundTrip(r2)
}

// hostPort is u's host and port in lower case, with the scheme's default
// port when u names none.
func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		switch u.Scheme {
		case "https", "wss":
			port = "443"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// dialable turns a listen address into one this process can dial: a
// wildcard host (":8080", "0.0.0.0:8080", "[::]:8080") becomes loopback.
func dialable(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return ""
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
		if ip != nil && ip.To4() == nil {
			host = "::1"
		}
	}
	return net.JoinHostPort(host, port)
}
