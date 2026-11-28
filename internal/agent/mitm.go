// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/navpolicy"
)

// mitm terminates TLS for sessions on a bandwidth diet, so the proxy sees
// each request and response instead of an opaque tunnel. Its CA lives only
// in this process's memory; Chromium accepts the certificates it mints
// because the CA's public key is on --ignore-certificate-errors-spki-list,
// which leaves the system trust store untouched. Sessions without a diet
// never reach it.
type mitm struct {
	caCert  *x509.Certificate
	caKey   *ecdsa.PrivateKey
	leafKey *ecdsa.PrivateKey
	pin     string
	roots   *x509.CertPool
	resume  tls.ClientSessionCache

	mu    sync.Mutex
	certs map[string]*tls.Certificate

	srv   *http.Server
	ln    *connListener
	conns sync.Map // *tls.Conn -> *mitmConn
}

// mitmConn is one intercepted CONNECT tunnel.
type mitmConn struct {
	addr, host string
	rules      *egressRules
	transport  *http.Transport
	hijacked   atomic.Bool
	done       chan struct{}
	once       sync.Once
}

func (c *mitmConn) finish() { c.once.Do(func() { close(c.done) }) }

type mitmKey struct{}

// newMITM makes the per-agent CA. extraRoots are the session's own CA
// certificates (proxySettings.caCertificates), trusted for origins in
// addition to the system roots, as Chromium would.
func newMITM(e *egress, extraRoots []string) (*mitm, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tpl := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: "OpenBase session diet CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(30 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		roots = x509.NewCertPool()
	}
	for _, p := range extraRoots {
		for rest := []byte(p); ; {
			var b *pem.Block
			if b, rest = pem.Decode(rest); b == nil {
				break
			}
			if c, err := x509.ParseCertificate(b.Bytes); err == nil {
				roots.AddCert(c)
			}
		}
	}
	sum := sha256.Sum256(ca.RawSubjectPublicKeyInfo)
	m := &mitm{caCert: ca, caKey: caKey, leafKey: leafKey, pin: base64.StdEncoding.EncodeToString(sum[:]), roots: roots,
		resume: tls.NewLRUClientSessionCache(256), certs: map[string]*tls.Certificate{}, ln: newConnListener()}
	var protos http.Protocols
	protos.SetHTTP1(true)
	protos.SetHTTP2(true)
	m.srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { m.serveHTTP(e, w, r) }),
		Protocols: &protos, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, ErrorLog: log.New(io.Discard, "", 0),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if v, ok := m.conns.Load(c); ok {
				return context.WithValue(ctx, mitmKey{}, v)
			}
			return ctx
		},
		ConnState: func(c net.Conn, s http.ConnState) {
			v, ok := m.conns.Load(c)
			if !ok {
				return
			}
			switch s {
			case http.StateHijacked:
				v.(*mitmConn).hijacked.Store(true)
				m.conns.Delete(c)
			case http.StateClosed:
				m.conns.Delete(c)
				v.(*mitmConn).finish()
			}
		}}
	return m, nil
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return big.NewInt(time.Now().UnixNano())
	}
	return n
}

// run serves intercepted connections until ctx ends.
func (m *mitm) run(ctx context.Context) {
	go func() { _ = m.srv.Serve(m.ln) }()
	go func() { <-ctx.Done(); _ = m.srv.Close() }()
}

// cert returns a leaf for host signed by the CA, minted once per host.
func (m *mitm) cert(host string) (*tls.Certificate, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.certs[host]; c != nil {
		return c, nil
	}
	tpl := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(30 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(host); ip != nil {
		tpl.IPAddresses = []net.IP{ip}
	} else {
		tpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, m.caCert, &m.leafKey.PublicKey, m.caKey)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der, m.caCert.Raw}, PrivateKey: m.leafKey}
	if len(m.certs) > 4096 {
		clear(m.certs)
	}
	m.certs[host] = c
	return c, nil
}

// origin is the TLS configuration for the real server: verified against
// the system roots and the session's CAs, unless the session asked
// Chromium to ignore certificate errors.
func (m *mitm) origin(host string, protos []string, insecure bool) *tls.Config {
	return &tls.Config{ServerName: host, RootCAs: m.roots, NextProtos: protos, MinVersion: tls.VersionTLS12,
		ClientSessionCache: m.resume, InsecureSkipVerify: insecure} // #nosec G402 -- only when the session set ignoreCertificateErrors
}

// intercept takes over a CONNECT tunnel whose upstream is already dialed
// and checked. It returns when the browser's connection ends.
func (e *egress) intercept(client net.Conn, pending *bufio.Reader, upstream net.Conn, addr string, rules *egressRules) {
	m := e.mitm
	_ = client.SetReadDeadline(time.Now().Add(30 * time.Second))
	first, err := pending.Peek(1)
	_ = client.SetReadDeadline(time.Time{})
	if err != nil || first[0] != 0x16 {
		// Not TLS: relay it as before.
		splice(client, upstream, pending)
		return
	}
	rawHost, _, _ := net.SplitHostPort(addr)
	host, err := navpolicy.Host(rawHost)
	if err != nil {
		_ = upstream.Close()
		return
	}
	var originConn *tls.Conn
	var offered []string
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		for _, p := range hello.SupportedProtos {
			if p == "h2" || p == "http/1.1" {
				offered = append(offered, p)
			}
		}
		// The origin's handshake comes first so the browser is offered the
		// protocol the origin chose, and a certificate error at the origin
		// fails the browser's handshake instead of being hidden.
		originConn = tls.Client(upstream, m.origin(host, offered, rules.insecure))
		if err := originConn.HandshakeContext(hello.Context()); err != nil {
			return nil, err
		}
		leaf, err := m.cert(host)
		if err != nil {
			return nil, err
		}
		c := &tls.Config{Certificates: []tls.Certificate{*leaf}, MinVersion: tls.VersionTLS12}
		if p := originConn.ConnectionState().NegotiatedProtocol; p != "" {
			c.NextProtos = []string{p}
		}
		return c, nil
	}}
	browser := tls.Server(&buffered{Conn: client, r: pending}, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	err = browser.HandshakeContext(ctx)
	cancel()
	if err != nil {
		_ = browser.Close()
		_ = upstream.Close()
		return
	}
	conn := &mitmConn{addr: addr, host: host, rules: rules, done: make(chan struct{})}
	var first0 atomic.Pointer[tls.Conn]
	first0.Store(originConn)
	conn.transport = &http.Transport{
		DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if c := first0.Swap(nil); c != nil {
				return c, nil
			}
			raw, err := e.dialWith(ctx, rules, addr, true)
			if err != nil {
				return nil, err
			}
			c := tls.Client(raw, m.origin(host, offered, rules.insecure))
			if err := c.HandshakeContext(ctx); err != nil {
				_ = raw.Close()
				return nil, err
			}
			return c, nil
		},
		ForceAttemptHTTP2: true, DisableCompression: true, MaxIdleConnsPerHost: 4, IdleConnTimeout: 90 * time.Second,
		// A small per-stream window bounds what keeps arriving after the
		// diet cuts a response; Go's default is 4 MiB.
		HTTP2: &http.HTTP2Config{MaxReceiveBufferPerStream: 1 << 20, MaxReceiveBufferPerConnection: 4 << 20},
	}
	defer conn.transport.CloseIdleConnections()
	defer func() {
		if c := first0.Swap(nil); c != nil {
			_ = c.Close()
		}
	}()
	m.conns.Store(browser, conn)
	if !m.ln.push(browser) {
		m.conns.Delete(browser)
		_ = browser.Close()
		return
	}
	<-conn.done
}

// serveHTTP relays one intercepted request to its origin.
func (m *mitm) serveHTTP(e *egress, w http.ResponseWriter, r *http.Request) {
	conn, _ := r.Context().Value(mitmKey{}).(*mitmConn)
	if conn == nil {
		http.Error(w, "OpenBase egress proxy", http.StatusBadGateway)
		return
	}
	defer func() {
		if conn.hijacked.Load() {
			conn.finish()
		}
	}()
	// The certificate names one host, so Chromium sends only that host
	// here; anything else would bypass the tunnel's checks.
	if h, err := navpolicy.Host(hostOnly(r.Host)); err != nil || h != conn.host {
		http.Error(w, "Misdirected request", http.StatusMisdirectedRequest)
		return
	}
	e.dietServe(w, r, conn.rules, "https", conn.addr, conn.transport)
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return strings.Trim(hostport, "[]")
}

// dietServe applies the session's diet to one request and relays the rest.
func (e *egress) dietServe(w http.ResponseWriter, r *http.Request, rules *egressRules, scheme, addr string, rt http.RoundTripper) {
	host := rules.dietHost(r, addr)
	if reason := dietRequest(rules.diet, r, host); reason != "" {
		e.dietStats.block(reason, 0)
		dietBlocked(w, reason)
		return
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = scheme
			pr.Out.URL.Host = addr
			pr.Out.Host = pr.In.Host
			pr.Out.Header.Del("Proxy-Connection")
			pr.Out.Header.Del("Proxy-Authorization")
		},
		Transport:     rt,
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
		ModifyResponse: func(resp *http.Response) error {
			if reason := dietResponse(rules.diet, resp.Request, resp); reason != "" {
				return &dietCut{reason: reason, declared: resp.ContentLength}
			}
			if ct := resp.Header.Get("Content-Type"); strings.HasPrefix(ct, "image/") && resp.ContentLength < 0 && fetchDest(resp.Request) != "document" {
				resp.Body = &cappedBody{ReadCloser: resp.Body, stats: &e.dietStats}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			var cut *dietCut
			if errors.As(err, &cut) {
				e.dietStats.block(cut.reason, cut.declared)
				dietBlocked(w, cut.reason)
				return
			}
			if errors.Is(err, errDenied) {
				http.Error(w, "OpenBase blocked this destination", http.StatusForbidden)
				return
			}
			http.Error(w, "Destination unreachable", http.StatusBadGateway)
		},
	}
	rp.ServeHTTP(w, r)
}

// dietHost is the canonical host a request goes to: the authority the proxy
// dials (the CONNECT target, or the plain request's URL), never the Host
// header, which a request may set to something else.
func (*egressRules) dietHost(_ *http.Request, addr string) string {
	host, err := navpolicy.Host(hostOnly(addr))
	if err != nil {
		return ""
	}
	return host
}

// dietCut is the error ModifyResponse returns to cut a response.
type dietCut struct {
	reason   string
	declared int64
}

func (c *dietCut) Error() string { return "bandwidth diet: " + c.reason }

// connListener hands intercepted connections to the http.Server.
type connListener struct {
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newConnListener() *connListener {
	return &connListener{ch: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *connListener) push(c net.Conn) bool {
	select {
	case l.ch <- c:
		return true
	case <-l.closed:
		return false
	}
}

func (l *connListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *connListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (*connListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// mergeSPKIPins folds every --ignore-certificate-errors-spki-list flag into
// one: Chromium keeps only the last copy of a repeated switch, and both the
// self-connect endpoint and the diet interceptor pin a key.
func mergeSPKIPins(flags []string) []string {
	const prefix = "--ignore-certificate-errors-spki-list="
	var pins []string
	out := make([]string, 0, len(flags))
	for _, f := range flags {
		if v, ok := strings.CutPrefix(f, prefix); ok {
			pins = append(pins, v)
			continue
		}
		out = append(out, f)
	}
	if len(pins) > 0 {
		out = append(out, prefix+strings.Join(pins, ","))
	}
	return out
}
