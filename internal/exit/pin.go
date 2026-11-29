// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package exit

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/hostmatch"
)

// errPinMismatch means the control plane presented a certificate chain with
// none of the keys recorded at pairing: another certificate authority, or a
// machine in between. The exit refuses to connect.
var errPinMismatch = errors.New("the control plane's certificate does not match the one recorded at pairing; re-pair the exit if the control plane changed certificate authority")

// spki is the pin of a certificate: the SHA-256 of its public key info.
func spki(c *x509.Certificate) string {
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return "sha256/" + base64.StdEncoding.EncodeToString(sum[:])
}

// baseURL checks a control plane URL. Plain http is accepted only for a
// loopback host, where there is no network to protect the tunnel from.
func baseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("exit: the control plane URL must be an https URL")
	}
	if u.Scheme == "http" && !loopbackHost(u.Hostname()) {
		return nil, errors.New("exit: the control plane URL must use https; plain http is accepted only for localhost")
	}
	u.RawQuery, u.Fragment, u.RawPath = "", "", ""
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u, nil
}

func loopbackHost(h string) bool {
	if hostmatch.Under(strings.ToLower(h), "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(h)
	return err == nil && ip.Unmap().IsLoopback()
}

// rootPool reads extra trusted certificates (PEM) on top of the system's.
func rootPool(caFile string) (*x509.CertPool, error) {
	if caFile == "" {
		return nil, nil
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	b, err := os.ReadFile(caFile) //nolint:gosec // a file the user named
	if err != nil {
		return nil, err
	}
	if !pool.AppendCertsFromPEM(b) {
		return nil, errors.New("exit: the CA file holds no PEM certificate")
	}
	return pool, nil
}

// pinnedClient is the exit's HTTP client: normal certificate verification,
// then at least one key of the verified chain must be among pins. With no
// pins (pairing), seen receives the chain's keys instead. Redirects are not
// followed, so the credential never goes anywhere else.
func pinnedClient(roots *x509.CertPool, pins []string, seen func([]string)) *http.Client {
	return pinnedClientOver(roots, pins, seen, "tcp")
}

// pinnedClientOver is pinnedClient over one network: "tcp4" or "tcp6" force
// the address family and skip any HTTP proxy, so the control plane sees the
// machine's own address of that family; "tcp" is the usual dial.
func pinnedClientOver(roots *x509.CertPool, pins []string, seen func([]string), network string) *http.Client {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots,
		VerifyConnection: func(cs tls.ConnectionState) error {
			var keys []string
			for _, chain := range cs.VerifiedChains {
				for _, c := range chain {
					keys = append(keys, spki(c))
				}
			}
			if len(pins) == 0 {
				if seen != nil {
					seen(keys)
				}
				return nil
			}
			for _, k := range keys {
				if slices.Contains(pins, k) {
					return nil
				}
			}
			return errPinMismatch
		}}
	d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	proxy := http.ProxyFromEnvironment
	if network != "tcp" {
		proxy = nil
	}
	tr := &http.Transport{TLSClientConfig: cfg, Proxy: proxy, ForceAttemptHTTP2: false,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return d.DialContext(ctx, network, addr)
		},
		TLSHandshakeTimeout: 15 * time.Second, MaxIdleConnsPerHost: 4, IdleConnTimeout: 60 * time.Second}
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// chainKeys collects the keys pinnedClient saw during pairing.
type chainKeys struct {
	mu   sync.Mutex
	keys []string
}

func (c *chainKeys) add(keys []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range keys {
		if !slices.Contains(c.keys, k) {
			c.keys = append(c.keys, k)
		}
	}
}

func (c *chainKeys) list() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.keys)
}
