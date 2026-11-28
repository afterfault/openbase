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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	utls "github.com/refraction-networking/utls"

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
	// tap reads the browser's HTTP/2 frames (nil on HTTP/1.1); shapes
	// hands each request's capture to the origin connection's rewriter.
	tap    *h2Tap
	shapes sync.Map
	// newTransport builds the origin transport on the first request, when
	// the browser's HTTP/2 SETTINGS have been read.
	newTransport func() *http.Transport
	transportMu  sync.Mutex
	transport    *http.Transport
	hijacked     atomic.Bool
	done         chan struct{}
	once         sync.Once
}

func (c *mitmConn) roundTripper() *http.Transport {
	c.transportMu.Lock()
	defer c.transportMu.Unlock()
	if c.transport == nil {
		c.transport = c.newTransport()
	}
	return c.transport
}

func (c *mitmConn) closeIdle() {
	c.transportMu.Lock()
	defer c.transportMu.Unlock()
	if c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}

// window is the most of one response the origin may send before the
// proxy reads it: the browser's HTTP/2 stream window, which the origin
// connection copies, or dietStreamWindow on HTTP/1.1.
func (c *mitmConn) window() int64 {
	if c.tap != nil {
		if p, ok := c.tap.profile(); ok {
			return p.streamWindow()
		}
	}
	return dietStreamWindow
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
		certs: map[string]*tls.Certificate{}, ln: newConnListener()}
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

// intercept takes over a CONNECT tunnel whose upstream is already dialed
// and checked. It returns when the browser's connection ends. The origin
// gets a copy of the browser's handshake (shape.go), never Go's.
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
	var originConn *utls.UConn
	var hello []byte
	// Everything the TLS server reads from the browser is kept, and its
	// writes can be muted, so a tunnel whose origin refuses the
	// interceptor's handshake can still be relayed untouched: the
	// browser's own ClientHello is sent to a fresh origin connection and
	// the browser never sees the failed attempt.
	rec := &recordingConn{Conn: client, r: pending}
	fallback := false
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(info *tls.ClientHelloInfo) (*tls.Config, error) {
		// The origin's handshake comes first so the browser is offered the
		// protocol the origin chose, and a certificate error at the origin
		// fails the browser's handshake instead of being hidden. It copies
		// the browser's ClientHello; one that cannot be copied is relayed.
		if !rec.over {
			hello = slices.Clone(rec.buf)
		}
		var err error
		if hello == nil {
			err = errors.New("ClientHello not recorded")
		} else {
			originConn, err = m.shapedTLS(info.Context(), upstream, host, hello, rules.insecure, false)
		}
		if err != nil {
			if !rec.over {
				fallback = true
				rec.muted.Store(true)
			}
			return nil, err
		}
		leaf, err := m.cert(host)
		if err != nil {
			return nil, err
		}
		// No session tickets: a resumed browser handshake would carry a
		// pre_shared_key the origin never issued.
		c := &tls.Config{Certificates: []tls.Certificate{*leaf}, MinVersion: tls.VersionTLS12, SessionTicketsDisabled: true}
		if p := originConn.ConnectionState().NegotiatedProtocol; p != "" {
			c.NextProtos = []string{p}
		}
		return c, nil
	}}
	browser := tls.Server(rec, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	err = browser.HandshakeContext(ctx)
	cancel()
	if err != nil && fallback {
		_ = upstream.Close()
		e.passOn(client, rec, pending, addr, host, rules)
		return
	}
	if err != nil {
		_ = browser.Close()
		_ = upstream.Close()
		return
	}
	conn := &mitmConn{addr: addr, host: host, rules: rules, done: make(chan struct{})}
	var served net.Conn = browser
	if browser.ConnectionState().NegotiatedProtocol == "h2" {
		conn.tap = newH2Tap()
		served = &tapConn{Conn: browser, tap: conn.tap}
	}
	var first0 atomic.Pointer[shapedConn]
	first0.Store(newShapedConn(originConn, conn))
	conn.newTransport = func() *http.Transport {
		t := &http.Transport{
			DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				if c := first0.Swap(nil); c != nil {
					return c, nil
				}
				raw, err := e.dialWith(ctx, rules, addr, true)
				if err != nil {
					return nil, err
				}
				u, err := m.shapedTLS(ctx, raw, host, hello, rules.insecure, true)
				if err != nil {
					_ = raw.Close()
					return nil, err
				}
				c := newShapedConn(u, conn)
				if h2 := u.ConnectionState().NegotiatedProtocol == "h2"; h2 != (conn.tap != nil) {
					// The origin connection must speak the protocol the
					// browser speaks to the interceptor: HTTP/1.1 could not
					// carry the browser's HTTP/2 requests as it sent them, and
					// HTTP/2 without the browser's frames would show Go's.
					_ = u.Close()
					return nil, errors.New("origin connection negotiated another protocol than the browser")
				}
				return c, nil
			},
			ForceAttemptHTTP2: true, DisableCompression: true, MaxIdleConnsPerHost: 4, IdleConnTimeout: 90 * time.Second,
			// On HTTP/1.1 a small per-stream window would mean nothing; the
			// origin connection copies the browser's HTTP/2 windows.
			HTTP2: &http.HTTP2Config{MaxReceiveBufferPerStream: dietStreamWindow, MaxReceiveBufferPerConnection: 4 << 20},
		}
		if conn.tap != nil {
			if p, ok := conn.tap.profile(); ok {
				p.transport(t)
			}
		}
		return t
	}
	defer conn.closeIdle()
	defer func() {
		if c := first0.Swap(nil); c != nil {
			_ = c.Close()
		}
	}()
	m.conns.Store(served, conn)
	if !m.ln.push(served) {
		m.conns.Delete(served)
		_ = browser.Close()
		return
	}
	<-conn.done
}

// passOn relays a tunnel whose origin refused the interceptor's handshake
// untouched: a new origin connection, through the same destination checks,
// gets the browser's recorded ClientHello and everything after it. The host
// is learned, so its later tunnels are not intercepted at all. Chromium
// then checks the origin's certificate itself, as with no diet.
func (e *egress) passOn(client net.Conn, rec *recordingConn, pending io.Reader, addr, host string, rules *egressRules) {
	e.learned.Store(host, struct{}{})
	e.dietStats.passed.Add(1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	upstream, err := e.dialWith(ctx, rules, addr, true)
	cancel()
	if err != nil {
		_ = client.Close()
		return
	}
	defer upstream.Close() //nolint:errcheck // per tunnel
	if _, err := upstream.Write(rec.buf); err != nil {
		_ = client.Close()
		return
	}
	splice(client, upstream, pending)
}

// recordingConn is the browser side of an intercepted tunnel during the
// TLS handshake: it keeps the bytes read (up to maxRecorded) and can drop
// writes, so the handshake can be handed to the origin untouched.
type recordingConn struct {
	net.Conn
	r     io.Reader
	buf   []byte
	over  bool
	muted atomic.Bool
}

// maxRecorded bounds the replay buffer; a ClientHello is a few KiB.
const maxRecorded = 64 << 10

func (c *recordingConn) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if !c.over {
		if len(c.buf)+n > maxRecorded {
			c.over, c.buf = true, nil
		} else {
			c.buf = append(c.buf, p[:n]...)
		}
	}
	return n, err
}

func (c *recordingConn) Write(p []byte) (int, error) {
	if c.muted.Load() {
		return len(p), nil
	}
	return c.Conn.Write(p)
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
	if topLevel(r) {
		e.noteSite(conn.host)
	}
	shape := ""
	if conn.tap != nil {
		if c := conn.tap.take(r); c != nil {
			// Unguessable, so no request can name another's capture.
			shape = rand.Text()
			conn.shapes.Store(shape, c)
			defer conn.shapes.Delete(shape)
		}
	}
	e.dietServe(w, r, conn.rules, "https", conn.addr, conn.roundTripper(), conn.window(), shape, e.learn)
}

// learn records host as one whose tunnels are relayed untouched. It reports
// false when the host was already learned, so a page is retried once.
func (e *egress) learn(host string) bool {
	_, had := e.learned.LoadOrStore(host, struct{}{})
	return !had
}

// errChallenged replaces an intercepted page the origin refused.
var errChallenged = errors.New("origin challenged the interceptor")

// challenged reports whether resp is a refused top-level page: a GET or
// HEAD document answered 403, 429 or 503, the answers of bot checks that
// judge the client by its connection. A site that refuses
// every client costs one extra round trip and loses the diet for its host;
// a site that only refuses the interceptor loads.
func challenged(r *http.Request, resp *http.Response) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead || fetchDest(r) != "document" {
		return false
	}
	switch resp.StatusCode {
	case http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return true
	}
	return false
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return strings.Trim(hostport, "[]")
}

// dietServe applies the session's diet to one request and relays the rest.
// window is the most of a response the origin may send before the proxy
// reads it (notFetched); shape names the browser's capture of the request
// for the HTTP/2 rewriter (shapeHeader), or is empty.
//
// learn is set for intercepted TLS: a page the origin refuses (challenged)
// is answered with a redirect to itself and the connection is closed, after
// learn marks the host, so the browser fetches it again over a tunnel the
// proxy relays untouched, with Chromium's own handshake.
func (e *egress) dietServe(w http.ResponseWriter, r *http.Request, rules *egressRules, scheme, addr string, rt http.RoundTripper, window int64, shape string, learn func(string) bool) {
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
			// Only the proxy names a capture: a page's own hint could take
			// another request's shape or reach the origin.
			pr.Out.Header.Del(shapeHeader)
			if shape != "" {
				pr.Out.Header.Set(shapeHeader, shape)
			}
		},
		Transport:     rt,
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
		ModifyResponse: func(resp *http.Response) error {
			if learn != nil && host != "" && challenged(r, resp) && learn(host) {
				e.dietStats.passed.Add(1)
				return errChallenged
			}
			if reason := dietResponse(rules.diet, resp.Request, resp); reason != "" {
				return &dietCut{reason: reason, saved: notFetched(resp, window)}
			}
			if ct := resp.Header.Get("Content-Type"); strings.HasPrefix(ct, "image/") && resp.ContentLength < 0 && cuttable(resp.Request) && fetchDest(resp.Request) == "image" {
				resp.Body = &cappedBody{ReadCloser: resp.Body, stats: &e.dietStats}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if errors.Is(err, errChallenged) {
				// Connection: close makes the HTTP/1.1 server close the
				// connection and the HTTP/2 server send GOAWAY, so the
				// redirect is fetched over a new tunnel.
				w.Header().Set("Location", "https://"+r.Host+r.URL.RequestURI())
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Connection", "close")
				w.Header().Set("X-OpenBase-Diet", "passthrough")
				w.WriteHeader(http.StatusTemporaryRedirect)
				return
			}
			var cut *dietCut
			if errors.As(err, &cut) {
				e.dietStats.block(cut.reason, cut.saved)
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
	reason string
	saved  int64 // notFetched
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
