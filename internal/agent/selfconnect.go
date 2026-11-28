// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/coder/websocket"
)

// selfConnect answers the session's own public connectUrl inside the container.
//
// Stagehand 4 tells the extension it runs inside the browser to open a second
// CDP connection to the same connectUrl the client used. On Browserbase that
// URL is public; inside an OpenBase session container it points at the
// container itself (loopback installs) or at a host the session network may not
// reach. The agent therefore listens on the connect port on loopback, Chromium
// resolves the connect host to loopback, and for wss the agent presents an
// ephemeral certificate that Chromium trusts by its SPKI pin. These connections
// never pass through the gateway, so they do not count as clients for a
// session's keepAlive lifecycle.
type selfConnect struct {
	addr  string
	flags []string
	tls   *tls.Config
	mu    sync.RWMutex
	hash  [sha256.Size]byte
}

// setDigest replaces the accepted signing key when a pooled browser is claimed.
func (p *selfConnect) setDigest(digest string) error {
	raw, err := hex.DecodeString(digest)
	if err != nil || len(raw) != sha256.Size {
		return errors.New("invalid signing key digest")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	copy(p.hash[:], raw)
	return nil
}

var errSelfConnectUnsupported = errors.New("connect host is not reachable from inside the session")

// planSelfConnect validates the connect URL and works out the listener and the
// Chromium flags. It returns errSelfConnectUnsupported for shapes it cannot
// serve, which the caller logs and tolerates: only Stagehand needs this path.
func planSelfConnect(sc *contract.SelfConnect) (*selfConnect, error) {
	u, err := url.Parse(sc.ConnectURL)
	if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Hostname() == "" {
		return nil, errors.New("invalid connect URL")
	}
	raw, err := hex.DecodeString(sc.SigningKeySHA256)
	if err != nil || len(raw) != sha256.Size {
		return nil, errors.New("invalid signing key digest")
	}
	p := &selfConnect{}
	copy(p.hash[:], raw)
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = map[string]string{"ws": "80", "wss": "443"}[u.Scheme]
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || n == contract.AgentPort || n == debugPort {
		return nil, errSelfConnectUnsupported
	}
	bind := "127.0.0.1"
	if ip := net.ParseIP(host); ip != nil {
		// Chromium never resolves IP literals, so only loopback addresses land here.
		if !ip.IsLoopback() {
			return nil, errSelfConnectUnsupported
		}
		bind = ip.String()
	} else {
		p.flags = append(p.flags, "--host-resolver-rules=MAP "+host+" 127.0.0.1")
	}
	p.addr = net.JoinHostPort(bind, port)
	if u.Scheme == "wss" {
		cert, pin, err := ephemeralCert(host)
		if err != nil {
			return nil, err
		}
		p.tls = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
		p.flags = append(p.flags, "--ignore-certificate-errors-spki-list="+pin)
	}
	return p, nil
}

// ephemeralCert makes a self-signed certificate for host and returns it with
// the base64 SHA-256 of its SubjectPublicKeyInfo, the form Chromium's
// --ignore-certificate-errors-spki-list expects.
func ephemeralCert(host string) (tls.Certificate, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return tls.Certificate{}, "", err
	}
	tpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(7 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(host); ip != nil {
		tpl.IPAddresses = []net.IP{ip}
	} else {
		tpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, base64.StdEncoding.EncodeToString(sum[:]), nil
}

// serve runs the listener until ctx ends. Startup failures are logged and the
// session continues without the self-connect path.
func (p *selfConnect) serve(ctx context.Context, a *api, logger *slog.Logger) (stop func()) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", p.addr)
	if err != nil {
		logger.Warn("self-connect listener unavailable; in-browser clients of the connect URL will fail")
		return func() {}
	}
	if p.tls != nil {
		ln = tls.NewListener(ln, p.tls)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { p.handle(w, r, a) }),
		ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan struct{})
	go func() { _ = server.Serve(ln); close(done) }()
	return func() { _ = server.Close(); <-done }
}

func (p *selfConnect) handle(w http.ResponseWriter, r *http.Request, a *api) {
	key := r.URL.Query().Get("signingKey")
	presented := sha256.Sum256([]byte(key))
	p.mu.RLock()
	want := p.hash
	p.mu.RUnlock()
	if key == "" || subtle.ConstantTimeCompare(presented[:], want[:]) != 1 {
		wsrelay.HTTPError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	v := a.ready.Load()
	if v == nil {
		wsrelay.HTTPError(w, http.StatusServiceUnavailable, "Chromium unavailable")
		return
	}
	// The caller is an extension or page inside this browser, so its Origin is
	// chrome-extension:// or the page's own. The signing key is the credential.
	a.proxy(w, r, v.Endpoint, &websocket.AcceptOptions{InsecureSkipVerify: true})
}
