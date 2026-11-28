// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// dietOrigin is an HTTPS server (HTTP/2 and HTTP/1.1) with the kinds of
// responses the diet decides on.
func dietOrigin(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<title>diet</title><p>hello</p>")
	})
	body := func(ct string, n int, declare bool) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", ct)
			if declare {
				w.Header().Set("Content-Length", strconv.Itoa(n))
			} else {
				_, _ = w.Write(make([]byte, 1024))
				w.(http.Flusher).Flush()
				n -= 1024
			}
			_, _ = w.Write(make([]byte, n))
		}
	}
	mux.HandleFunc("/font.woff2", body("font/woff2", 20<<10, true))
	mux.HandleFunc("/big.jpg", body("image/jpeg", 300<<10, true))
	mux.HandleFunc("/small.png", body("image/png", 2<<10, true))
	mux.HandleFunc("/clip", body("video/mp4", 100<<10, true))
	mux.HandleFunc("/stream.jpg", body("image/jpeg", 400<<10, false))
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "upgrade required", http.StatusUpgradeRequired)
			return
		}
		c, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer c.Close() //nolint:errcheck // test
		_, _ = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_, _ = io.Copy(c, buf)
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func pemOf(c *x509.Certificate) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))
}

// dietProxy starts the egress proxy with its interceptor, as startEgress
// does, and returns it with a pool that trusts the interceptor's CA (what
// the SPKI flag does for Chromium).
func dietProxy(t *testing.T, cfg *contract.Egress, roots ...string) (*egress, *url.URL, *x509.CertPool) {
	t.Helper()
	e, err := newEgress(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if e.mitm, err = newMITM(e, roots); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	e.mitm.run(ctx)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	pool := x509.NewCertPool()
	pool.AddCert(e.mitm.caCert)
	return e, u, pool
}

// dietClient is the tests' browser. The proxy's origin connections copy
// the browser's HTTP/2 windows; this one grants dietStreamWindow per
// stream, so a cut response lets at most that much arrive.
func dietClient(proxy *url.URL, pool *x509.CertPool) *http.Client {
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: pool}, ForceAttemptHTTP2: true,
		HTTP2: &http.HTTP2Config{MaxReceiveBufferPerStream: dietStreamWindow}}}
}

type got struct {
	status int
	diet   string
	n      int
	proto  int
	issuer string
	err    error
}

func fetch(c *http.Client, target, dest string) got {
	req, _ := http.NewRequest(http.MethodGet, target, nil)
	if dest != "" {
		req.Header.Set("Sec-Fetch-Dest", dest)
	}
	if dest == "document" {
		req.Header.Set("Sec-Fetch-Mode", "navigate")
	}
	resp, err := c.Do(req)
	if err != nil {
		return got{err: err}
	}
	defer resp.Body.Close() //nolint:errcheck // test
	b, err := io.ReadAll(resp.Body)
	g := got{status: resp.StatusCode, diet: resp.Header.Get("X-OpenBase-Diet"), n: len(b), proto: resp.ProtoMajor, err: err}
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		g.issuer = resp.TLS.PeerCertificates[0].Issuer.CommonName
	}
	return g
}

func TestDietInterceptsAndClassifies(t *testing.T) {
	origin := dietOrigin(t)
	e, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent}, pemOf(origin.Certificate()))
	c := dietClient(proxy, pool)
	page := fetch(c, origin.URL+"/", "document")
	if page.err != nil || page.status != 200 || page.issuer != "OpenBase session diet CA" || page.proto != 2 {
		t.Fatalf("page through the interceptor: %+v", page)
	}
	for _, tc := range []struct {
		path, dest, reason string
		status             int
	}{
		{"/font.woff2", "font", "font", 403},
		{"/font.woff2", "empty", "", 200}, // fetch(): the app reads it whole
		{"/clip", "video", "media", 403},
		{"/clip", "empty", "", 200}, // fetch() of media: never cut
		{"/big.jpg", "image", "large-image", 403},
		{"/big.jpg", "empty", "", 200},
		{"/small.png", "image", "", 200},
	} {
		g := fetch(c, origin.URL+tc.path, tc.dest)
		if g.err != nil || g.status != tc.status || g.diet != tc.reason {
			t.Errorf("%s (%s): %+v, want %d %q", tc.path, tc.dest, g, tc.status, tc.reason)
		}
	}
	// An image that does not declare its length is cut at the cap.
	if g := fetch(c, origin.URL+"/stream.jpg", "image"); g.err == nil && g.n >= 400<<10 {
		t.Errorf("undeclared large image passed whole: %+v", g)
	}
	blocked, aborted := e.dietStats.snapshot()
	// Saved: big.jpg's declared 300 KiB past the 256 KiB the origin may
	// already have sent; the undeclared image adds nothing.
	if blocked["font"] != 1 || blocked["media"] != 1 || blocked["large-image"] != 2 || aborted != (300-256)<<10 {
		t.Errorf("stats %v aborted %d", blocked, aborted)
	}
	if e.all.Load() == 0 || e.bytes.Load() != 0 {
		t.Errorf("all=%d upstream=%d: direct bytes must count as egress, not proxy", e.all.Load(), e.bytes.Load())
	}
	var u map[string]any
	raw, _ := json.Marshal(e.usage())
	if json.Unmarshal(raw, &u) != nil || u["diet"].(map[string]any)["mode"] != "agent" {
		t.Errorf("usage report %s", raw)
	}
	// A request whose Host is not the tunnel's host is refused.
	req, _ := http.NewRequest(http.MethodGet, origin.URL+"/", nil)
	req.Host = "example.com"
	if resp, err := c.Do(req); err != nil || resp.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("misdirected request: %v %v", resp, err)
	} else {
		_ = resp.Body.Close()
	}
}

func TestDietStrictBlocksImages(t *testing.T) {
	origin := dietOrigin(t)
	_, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietStrict}, pemOf(origin.Certificate()))
	c := dietClient(proxy, pool)
	if g := fetch(c, origin.URL+"/small.png", "image"); g.status != 403 || g.diet != "image" {
		t.Errorf("strict image: %+v", g)
	}
	if g := fetch(c, origin.URL+"/", "document"); g.status != 200 {
		t.Errorf("strict page: %+v", g)
	}
}

func TestDietOriginCertificateFailure(t *testing.T) {
	origin := dietOrigin(t)
	// The origin's CA is not trusted by the interceptor: the tunnel is
	// relayed untouched, so the browser checks the origin's certificate
	// itself. A browser that does not trust it fails, rather than the
	// interceptor vouching for an unverified server.
	e, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent})
	if g := fetch(dietClient(proxy, pool), origin.URL+"/", "document"); g.err == nil {
		t.Fatalf("untrusted origin was served: %+v", g)
	}
	// A browser that trusts it (Chromium fetches missing intermediates the
	// interceptor cannot) gets the origin's own certificate.
	direct := x509.NewCertPool()
	direct.AddCert(origin.Certificate())
	if g := fetch(dietClient(proxy, direct), origin.URL+"/", "document"); g.err != nil || g.status != 200 || g.issuer == "OpenBase session diet CA" {
		t.Fatalf("handshake fallback: %+v", g)
	}
	if e.dietStats.passed.Load() == 0 {
		t.Fatal("fallback not counted")
	}
	// ignoreCertificateErrors carries through to the origin.
	_, proxy, pool = dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent, IgnoreCertificateErrors: true})
	if g := fetch(dietClient(proxy, pool), origin.URL+"/", "document"); g.err != nil || g.status != 200 {
		t.Fatalf("ignoreCertificateErrors: %+v", g)
	}
}

func TestDietOffDoesNotIntercept(t *testing.T) {
	origin := dietOrigin(t)
	_, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}}, pemOf(origin.Certificate()))
	if g := fetch(dietClient(proxy, pool), origin.URL+"/", "document"); g.err == nil {
		t.Fatalf("diet off presented the interceptor's certificate: %+v", g)
	}
	direct := x509.NewCertPool()
	direct.AddCert(origin.Certificate())
	g := fetch(dietClient(proxy, direct), origin.URL+"/font.woff2", "font")
	if g.err != nil || g.status != 200 || g.issuer == "OpenBase session diet CA" {
		t.Fatalf("diet off: %+v", g)
	}
}

func TestDietWebSocketUpgrade(t *testing.T) {
	origin := dietOrigin(t)
	_, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent}, pemOf(origin.Certificate()))
	raw, err := net.Dial("tcp", proxy.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close() //nolint:errcheck // test
	host := strings.TrimPrefix(origin.URL, "https://")
	_, _ = io.WriteString(raw, "CONNECT "+host+" HTTP/1.1\r\nHost: "+host+"\r\n\r\n")
	br := bufio.NewReader(raw)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	_ = resp.Body.Close()
	tc := tls.Client(&buffered{Conn: raw, r: br}, &tls.Config{RootCAs: pool, ServerName: "127.0.0.1", NextProtos: []string{"http/1.1"}})
	_, _ = io.WriteString(tc, "GET /ws HTTP/1.1\r\nHost: "+host+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-Fetch-Dest: websocket\r\n\r\n")
	tr := bufio.NewReader(tc)
	resp, err = http.ReadResponse(tr, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	_ = resp.Body.Close()
	_, _ = io.WriteString(tc, "ping")
	echo := make([]byte, 4)
	if _, err := io.ReadFull(tr, echo); err != nil || string(echo) != "ping" {
		t.Fatalf("echo %q %v", echo, err)
	}
}

func TestDietThroughUpstreamProxy(t *testing.T) {
	origin := dietOrigin(t)
	seen := make(chan string, 8)
	up := fakeUpstream(t, seen)
	e, proxy, pool := dietProxy(t, &contract.Egress{Diet: dietAgent, Routes: []contract.ProxyRoute{{Server: "http://" + up, Trusted: true}}}, pemOf(origin.Certificate()))
	c := dietClient(proxy, pool)
	if g := fetch(c, origin.URL+"/", "document"); g.err != nil || g.status != 200 {
		t.Fatalf("page via upstream: %+v", g)
	}
	if g := fetch(c, origin.URL+"/font.woff2", "font"); g.status != 403 {
		t.Fatalf("font via upstream: %+v", g)
	}
	if s := <-seen; !strings.HasPrefix(s, "CONNECT 127.0.0.1:") {
		t.Fatalf("upstream saw %q", s)
	}
	if e.bytes.Load() == 0 || e.all.Load() < e.bytes.Load() {
		t.Fatalf("proxy bytes %d, all %d", e.bytes.Load(), e.all.Load())
	}
}

func TestDietKeepsPrivateRangesBlocked(t *testing.T) {
	origin := dietOrigin(t)
	_, proxy, pool := dietProxy(t, &contract.Egress{Diet: dietAgent}, pemOf(origin.Certificate()))
	if g := fetch(dietClient(proxy, pool), origin.URL+"/", "document"); g.err == nil || !strings.Contains(g.err.Error(), "Forbidden") {
		t.Fatalf("loopback origin reached with a diet: %+v", g)
	}
}

func TestDietPlainHTTP(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plain") }))
	defer origin.Close()
	_, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent})
	c := dietClient(proxy, pool)
	if g := fetch(c, origin.URL+"/a.woff2", ""); g.status != 403 || g.diet != "font" {
		t.Fatalf("plain font: %+v", g)
	}
	if g := fetch(c, origin.URL+"/", ""); g.status != 200 || g.n != 5 {
		t.Fatalf("plain page: %+v", g)
	}
}

func TestDietRejectsUnknownMode(t *testing.T) {
	if _, err := newEgress(&contract.Egress{Diet: "lite"}); err == nil {
		t.Fatal("unknown diet accepted")
	}
}

func TestDietRequestClassifier(t *testing.T) {
	for _, tc := range []struct {
		mode, url, host, want string
		h                     map[string]string
	}{
		{dietAgent, "https://x.test/", "x.test", "", map[string]string{"Sec-Fetch-Dest": "document"}},
		{dietAgent, "https://ads.doubleclick.net/", "ads.doubleclick.net", "", map[string]string{"Sec-Fetch-Dest": "document"}},
		{dietAgent, "https://ads.doubleclick.net/x.js", "ads.doubleclick.net", "ads", map[string]string{"Sec-Fetch-Dest": "script"}},
		{dietAgent, "https://notdoubleclick.net/x.js", "notdoubleclick.net", "", map[string]string{"Sec-Fetch-Dest": "script"}},
		{dietAgent, "https://x.test/next", "x.test", "prefetch", map[string]string{"Sec-Fetch-Dest": "document", "Sec-Purpose": "prefetch"}},
		{dietAgent, "https://x.test/n.js", "x.test", "prefetch", map[string]string{"Sec-Fetch-Dest": "script", "Sec-Purpose": "prefetch;prerender"}},
		{dietAgent, "https://x.test/a.css", "x.test", "", map[string]string{"Sec-Fetch-Dest": "style"}},
		{dietAgent, "https://x.test/sub.vtt", "x.test", "media", map[string]string{"Sec-Fetch-Dest": "track"}},
		{dietAgent, "https://x.test/p.jpg", "x.test", "", map[string]string{"Sec-Fetch-Dest": "image"}},
		{dietStrict, "https://x.test/p.jpg", "x.test", "image", map[string]string{"Sec-Fetch-Dest": "image"}},
		{dietStrict, "https://x.test/m.json", "x.test", "manifest", map[string]string{"Sec-Fetch-Dest": "manifest"}},
		{dietAgent, "http://x.test/p", "x.test", "", map[string]string{"Accept": "image/avif,image/webp"}},
		{dietStrict, "http://x.test/p", "x.test", "image", map[string]string{"Accept": "image/avif,image/webp"}},
		{dietAgent, "http://x.test/v.mp4", "x.test", "media", nil},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.url, nil)
		for k, v := range tc.h {
			r.Header.Set(k, v)
		}
		if got := dietRequest(tc.mode, r, tc.host); got != tc.want {
			t.Errorf("%s %s %v: %q, want %q", tc.mode, tc.url, tc.h, got, tc.want)
		}
	}
}

func TestMergeSPKIPins(t *testing.T) {
	got := mergeSPKIPins([]string{"--a", "--ignore-certificate-errors-spki-list=X", "--b", "--ignore-certificate-errors-spki-list=Y"})
	if strings.Join(got, " ") != "--a --b --ignore-certificate-errors-spki-list=X,Y" {
		t.Fatal(got)
	}
	if got := mergeSPKIPins([]string{"--a"}); len(got) != 1 {
		t.Fatal(got)
	}
}

// A request inside an intercepted tunnel goes only to the CONNECT target: a
// Host header for another host is refused, never relayed elsewhere.
func TestDietHostHeaderDoesNotRedirect(t *testing.T) {
	origin := dietOrigin(t)
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "other origin") }))
	defer other.Close()
	_, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent}, pemOf(origin.Certificate()))
	c := dietClient(proxy, pool)
	for _, host := range []string{strings.TrimPrefix(other.URL, "https://"), "ads.doubleclick.net", "169.254.169.254"} {
		req, _ := http.NewRequest(http.MethodGet, origin.URL+"/", nil)
		req.Host = host
		req.Header.Set("Sec-Fetch-Dest", "script")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("Host %s: %v", host, err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if strings.HasPrefix(host, "127.0.0.1:") {
			// Same host, another port: still the CONNECT target's page.
			if resp.StatusCode != 200 || !strings.Contains(string(b), "hello") {
				t.Fatalf("Host %s: %d %q, want the CONNECT target's page", host, resp.StatusCode, b)
			}
		} else if resp.StatusCode != http.StatusMisdirectedRequest {
			t.Fatalf("Host %s: %d %q, want 421", host, resp.StatusCode, b)
		}
	}
}

// Ad hosts match by canonical host: case, a trailing dot and a port do not
// slip past, and look-alike names that only contain an entry do not match.
func TestDietAdHostSpellings(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "https://x.test/x.js", nil)
	r.Header.Set("Sec-Fetch-Dest", "script")
	var rules egressRules
	for addr, want := range map[string]string{
		"ads.doubleclick.net:443": "ads", "ADS.DoubleClick.NET.:443": "ads", "doubleclick.net.:443": "ads",
		"xn--doubleclick-.net:443": "", "doubleclick.net.evil.test:443": "", "evil-doubleclick.net:443": "",
		"notdoubleclick.net:443": "", "doubleclick.network:443": "", "[::1]:443": "",
	} {
		if got := dietRequest(dietAgent, r, rules.dietHost(r, addr)); got != want {
			t.Errorf("%s: %q, want %q", addr, got, want)
		}
	}
}

// An upstream proxy's password never shows in what the browser is answered
// when the upstream cannot be reached, with or without a diet.
func TestDietUpstreamFailureHidesCredentials(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := ln.Addr().String()
	_ = ln.Close()
	const secret = "s3cr3t-proxy-pass"
	for _, diet := range []string{"", dietAgent} {
		_, proxy, _ := dietProxy(t, &contract.Egress{Diet: diet, Routes: []contract.ProxyRoute{{Server: "http://" + dead, Username: "user", Password: secret, Trusted: true}}})
		for _, raw := range []string{"CONNECT example.test:443 HTTP/1.1\r\nHost: example.test:443\r\n\r\n", "GET http://example.test/ HTTP/1.1\r\nHost: example.test\r\n\r\n"} {
			c, err := net.Dial("tcp", proxy.Host)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.WriteString(c, raw)
			_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
			b, _ := io.ReadAll(c)
			_ = c.Close()
			if !strings.HasPrefix(string(b), "HTTP/1.1 ") || strings.HasPrefix(string(b), "HTTP/1.1 200") {
				t.Fatalf("diet %q %q: answered %q", diet, raw[:8], b)
			}
			if strings.Contains(string(b), secret) || strings.Contains(string(b), "dXNlcjpzM2NyM3Q") {
				t.Fatalf("diet %q: password in the answer: %q", diet, b)
			}
		}
	}
}

// challengeOrigin refuses pages to clients that present no client
// certificate, and serves them to the test's "browser", which presents
// one: a stand-in for a check the interceptor cannot pass even with the
// browser's handshake copied, since it never holds the browser's keys.
func challengeOrigin(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "Just a moment...", http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, "<title>real page</title>")
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// clientCert is a self-signed certificate for the challenge test's browser.
func clientCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "browser"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestDietChallengedPagePassesThrough(t *testing.T) {
	origin := challengeOrigin(t)
	e, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent}, pemOf(origin.Certificate()))
	pool.AddCert(origin.Certificate())
	cert := clientCert(t)
	for _, h2 := range []bool{true, false} {
		tr := &http.Transport{Proxy: http.ProxyURL(proxy), ForceAttemptHTTP2: h2,
			TLSClientConfig: &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{cert}}}
		if !h2 {
			tr.TLSClientConfig.NextProtos = []string{"http/1.1"}
		}
		c := &http.Client{Transport: tr}
		// A subresource refused through the interceptor is returned as is
		// and teaches nothing.
		if g := fetch(c, origin.URL+"/x.js", "script"); g.status != 403 || g.issuer != "OpenBase session diet CA" {
			t.Fatalf("h2=%v subresource: %+v", h2, g)
		}
		// The page is redirected to itself once and then fetched over an
		// untouched tunnel with the browser's own handshake.
		g := fetch(c, origin.URL+"/page", "document")
		if g.err != nil || g.status != 200 || g.issuer == "OpenBase session diet CA" {
			t.Fatalf("h2=%v challenged page: %+v", h2, g)
		}
		if g := fetch(c, origin.URL+"/x.js", "script"); g.status != 200 || g.issuer == "OpenBase session diet CA" {
			t.Fatalf("h2=%v learned host still intercepted: %+v", h2, g)
		}
		e.learned.Clear()
		e.sites.Clear()
		tr.CloseIdleConnections()
	}
	if e.dietStats.passed.Load() < 4 {
		t.Fatalf("passed %d", e.dietStats.passed.Load())
	}
}

func TestDietChallengeDoesNotLoop(t *testing.T) {
	// A site that refuses everyone is redirected once, then its refusal is
	// returned: the second answer comes over the untouched tunnel.
	origin := challengeOrigin(t)
	_, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent}, pemOf(origin.Certificate()))
	pool.AddCert(origin.Certificate())
	redirects := 0
	c := dietClient(proxy, pool)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { redirects++; return nil }
	if g := fetch(c, origin.URL+"/page", "document"); g.status != 403 || redirects != 1 || g.issuer == "OpenBase session diet CA" {
		t.Fatalf("refused page: %+v after %d redirects", g, redirects)
	}
	// POST is never replayed.
	req, _ := http.NewRequest(http.MethodPost, origin.URL+"/form", strings.NewReader("a=1"))
	req.Header.Set("Sec-Fetch-Dest", "document")
	resp, err := dietClient(proxy, pool).Do(req)
	if err != nil || resp.StatusCode != 403 {
		t.Fatalf("POST: %v %v", resp, err)
	}
	_ = resp.Body.Close()
}

func TestPassHostSpellings(t *testing.T) {
	for host, want := range map[string]bool{
		"challenges.cloudflare.com": true, "js.hcaptcha.com": true, "geo.captcha-delivery.com": true,
		"cloudflare.com": false, "evilhcaptcha.com": false, "hcaptcha.com.example.net": false, "": false,
	} {
		if passHost(host) != want {
			t.Errorf("passHost(%q) = %v", host, !want)
		}
	}
}

// A vendor's own app calls hosts on the vendor's domain: same-site, so the
// ad rule does not apply. As a third party, its tracker hostnames are still
// refused; its app hostnames are not listed at all.
func TestDietFirstPartyVendorApps(t *testing.T) {
	for _, c := range []struct{ url, dest, site, ref, want string }{
		{"https://api.mixpanel.com/api/2.0/x", "empty", "same-site", "", ""},
		{"https://app.segment.com/api/x", "empty", "same-origin", "", ""},
		{"https://api.newrelic.com/graphql", "empty", "same-site", "", ""},
		{"https://app.amplitude.com/x", "empty", "same-origin", "", ""},
		{"https://insights.hotjar.com/api/x", "empty", "same-origin", "", ""},
		{"https://insights.hotjar.com/api/x", "empty", "cross-site", "", ""}, // the app, embedded elsewhere
		{"https://api-js.mixpanel.com/track", "empty", "same-site", "", ""},  // the vendor's own dashboard tracking itself
		{"https://ads.doubleclick.net/x.js", "script", "same-site", "", ""},
		// Third parties: tracker hostnames are refused.
		{"https://api-js.mixpanel.com/track", "empty", "cross-site", "", "ads"},
		{"https://cdn.segment.com/analytics.js", "script", "cross-site", "", "ads"},
		{"https://static.hotjar.com/c/hotjar.js", "script", "cross-site", "", "ads"},
		{"https://bam.nr-data.net/1/x", "empty", "cross-site", "", "ads"},
		{"https://ads.doubleclick.net/x.js", "script", "cross-site", "", "ads"},
		// Plain http (no Sec-Fetch headers): the Referer's site decides.
		{"http://ads.doubleclick.net/x.js", "", "", "http://www.doubleclick.net/", ""},
		{"http://ads.doubleclick.net/x.js", "", "", "http://news.example/", "ads"},
		{"http://ads.doubleclick.net/x.js", "", "", "", "ads"},
		{"http://ads.doubleclick.net/x.js", "", "", "http://doubleclick.net.evil.test/", "ads"},
	} {
		r := httptest.NewRequest(http.MethodGet, c.url, nil)
		for k, v := range map[string]string{"Sec-Fetch-Dest": c.dest, "Sec-Fetch-Site": c.site, "Referer": c.ref} {
			if v != "" {
				r.Header.Set(k, v)
			}
		}
		if got := dietRequest(dietAgent, r, r.URL.Hostname()); got != c.want {
			t.Errorf("%s dest=%q site=%q ref=%q: %q, want %q", c.url, c.dest, c.site, c.ref, got, c.want)
		}
	}
}

// Login and SSO hosts load as third parties on every site that offers
// "Log in with ...": the diet never refuses them.
func TestDietNeverBlocksLogin(t *testing.T) {
	for _, host := range []string{
		"connect.facebook.net", "www.facebook.com", "accounts.google.com", "apis.google.com", "www.gstatic.com",
		"ssl.gstatic.com", "www.google.com", "www.recaptcha.net", "appleid.apple.com", "appleid.cdn-apple.com",
		"login.microsoftonline.com", "aadcdn.msauth.net", "alcdn.msauth.net", "login.live.com", "platform.linkedin.com",
		"static.licdn.com", "www.linkedin.com", "api.twitter.com", "platform.twitter.com", "github.com", "cdn.auth0.com",
		"js.stripe.com", "accounts.youtube.com", "www.paypal.com", "www.paypalobjects.com", "cdn.segment.io",
	} {
		for _, dest := range []string{"script", "empty", "iframe", "image"} {
			r := httptest.NewRequest(http.MethodGet, "https://"+host+"/sdk.js", nil)
			r.Header.Set("Sec-Fetch-Dest", dest)
			r.Header.Set("Sec-Fetch-Site", "cross-site")
			if got := dietRequest(dietAgent, r, host); got != "" {
				t.Errorf("%s (%s, cross-site): refused %q", host, dest, got)
			}
		}
	}
}

// Responses to script requests (fetch, XHR) and to anything but GET are
// never cut, whatever they carry: the app reads them.
func TestDietNeverCutsScriptResponses(t *testing.T) {
	for _, c := range []struct {
		method, dest, ct string
		n                int64
		want             string
	}{
		{"POST", "empty", "image/png", 2 << 20, ""},
		{"GET", "empty", "image/png", 2 << 20, ""},
		{"GET", "empty", "video/mp4", 2 << 20, ""},
		{"GET", "empty", "font/woff2", 1 << 10, ""},
		{"GET", "empty", "application/vnd.apple.mpegurl", 1 << 10, ""},
		{"POST", "image", "image/png", 2 << 20, ""},
		{"HEAD", "image", "image/png", 2 << 20, ""},
		{"GET", "iframe", "image/png", 2 << 20, ""},
		{"GET", "image", "image/png", 2 << 20, "large-image"},
		{"GET", "image", "image/png", 200 << 10, ""},
		{"GET", "video", "video/mp4", 1 << 10, "media"},
		{"GET", "font", "font/woff2", 1 << 10, "font"},
	} {
		r := httptest.NewRequest(c.method, "https://app.example/api/render", nil)
		r.Header.Set("Sec-Fetch-Dest", c.dest)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {c.ct}}, ContentLength: c.n}
		if got := dietResponse(dietAgent, r, resp); got != c.want {
			t.Errorf("%s dest=%s %s %d: %q, want %q", c.method, c.dest, c.ct, c.n, got, c.want)
		}
	}
}

func savedOrigin(t *testing.T, h2 bool, n int) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<p>hi</p>") })
	mux.HandleFunc("/hero.jpg", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Content-Length", strconv.Itoa(n))
		_, _ = w.Write(make([]byte, n))
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.EnableHTTP2 = h2
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// Bytes counted as saved were never fetched: saved plus what crossed the
// wire for a cut image never exceeds the image, on HTTP/2 (where the
// stream window lets part of it arrive) and HTTP/1.1.
func TestDietSavedBytesWereNotFetched(t *testing.T) {
	for _, n := range []int{600 << 10, 3 << 20} {
		for _, h2 := range []bool{true, false} {
			origin := savedOrigin(t, h2, n)
			e, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent}, pemOf(origin.Certificate()))
			c := dietClient(proxy, pool)
			if g := fetch(c, origin.URL+"/", "document"); g.status != 200 {
				t.Fatalf("page: %+v", g)
			}
			time.Sleep(200 * time.Millisecond)
			before := e.all.Load()
			if g := fetch(c, origin.URL+"/hero.jpg", "image"); g.diet != "large-image" {
				t.Fatalf("image not cut: %+v", g)
			}
			time.Sleep(700 * time.Millisecond)
			wire := e.all.Load() - before
			_, saved := e.dietStats.snapshot()
			t.Logf("n=%d h2=%v saved=%d wire=%d", n, h2, saved, wire)
			if saved != int64(n-dietStreamWindow) {
				t.Errorf("n=%d h2=%v: saved %d, want %d", n, h2, saved, n-dietStreamWindow)
			}
			if saved+wire > int64(n)+16<<10 {
				t.Errorf("n=%d h2=%v: %d counted as saved, but %d crossed the wire for that request", n, h2, saved, wire)
			}
		}
	}
}

// An upstream proxy that accepts the connection but refuses CONNECT (or hangs
// up) gets the browser an error answer; the failed tunnel is closed without a
// nil-pointer panic. CI run 46121122614 hit this when the "dead" port above
// was reused by another listener.
func TestDietUpstreamRefusesConnect(t *testing.T) {
	for name, answer := range map[string]string{"502": "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n", "hang-up": ""} {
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
				_, _ = bufio.NewReader(c).ReadString('\n')
				_, _ = io.WriteString(c, answer)
				_ = c.Close()
			}
		}()
		for _, diet := range []string{"", dietAgent} {
			_, proxy, _ := dietProxy(t, &contract.Egress{Diet: diet, Routes: []contract.ProxyRoute{{Server: "http://" + ln.Addr().String(), Trusted: true}}})
			for _, raw := range []string{"CONNECT example.test:443 HTTP/1.1\r\nHost: example.test:443\r\n\r\n", "GET http://example.test/ HTTP/1.1\r\nHost: example.test\r\n\r\n"} {
				c, err := net.Dial("tcp", proxy.Host)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = io.WriteString(c, raw)
				_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
				status, _ := bufio.NewReader(c).ReadString('\n')
				_ = c.Close()
				if !strings.HasPrefix(status, "HTTP/1.1 ") || strings.HasPrefix(status, "HTTP/1.1 200") {
					t.Fatalf("%s, diet %q %q: answered %q", name, diet, raw[:8], status)
				}
			}
		}
	}
}

func TestSiteOf(t *testing.T) {
	for host, want := range map[string]string{
		"www.example.co.uk": "example.co.uk", "cdn.example.co.uk": "example.co.uk", "example.com": "example.com",
		"a.b.github.io": "b.github.io", "127.0.0.1": "127.0.0.1", "[::1]": "::1", "localhost": "localhost",
	} {
		if got := siteOf(host); got != want {
			t.Errorf("siteOf(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestNoteNavigation(t *testing.T) {
	e := &egress{}
	e.noteNavigation("Page.navigate", []byte(`{"id":1,"method":"Page.navigate","params":{"url":"https://www.example.co.uk/x"}}`))
	e.noteNavigation("Target.createTarget", []byte(`{"id":2,"method":"Target.createTarget","params":{"url":"http://[2001:db8::1]:8080/"}}`))
	e.noteNavigation("Page.navigate", []byte(`{"id":3,"method":"Page.navigate","params":{"url":"data:text/html,hi"}}`))
	e.noteNavigation("Runtime.evaluate", []byte(`{"id":4,"method":"Runtime.evaluate","params":{"url":"https://other.test/"}}`))
	for host, want := range map[string]bool{"cdn.example.co.uk": true, "example.co.uk": true, "[2001:db8::1]": true,
		"example.com": false, "other.test": false, "co.uk": false} {
		if got := e.firstParty(host); got != want {
			t.Errorf("firstParty(%q) = %v, want %v", host, got, want)
		}
	}
}

// A first-party host is never intercepted: the browser's tunnel goes to
// the origin untouched, so its own certificate is seen and nothing is cut.
func TestDietFirstPartyConnectsDirectly(t *testing.T) {
	origin := dietOrigin(t)
	e, proxy, _ := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent}, pemOf(origin.Certificate()))
	e.noteSite("127.0.0.1")
	direct := x509.NewCertPool()
	direct.AddCert(origin.Certificate())
	c := dietClient(proxy, direct)
	for _, p := range []string{"/", "/font.woff2", "/big.jpg"} {
		if g := fetch(c, origin.URL+p, "font"); g.err != nil || g.status != 200 || g.issuer == "OpenBase session diet CA" {
			t.Errorf("%s: %+v", p, g)
		}
	}
	if blocked, _ := e.dietStats.snapshot(); len(blocked) != 0 || e.dietStats.passed.Load() == 0 {
		t.Errorf("blocked %v passed %d", blocked, e.dietStats.passed.Load())
	}
}

// A page opened through the interceptor makes its site first-party: the
// next tunnel to it is relayed untouched.
func TestDietDocumentMakesSiteFirstParty(t *testing.T) {
	origin := dietOrigin(t)
	e, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent}, pemOf(origin.Certificate()))
	pool.AddCert(origin.Certificate())
	if g := fetch(dietClient(proxy, pool), origin.URL+"/", "document"); g.status != 200 || g.issuer != "OpenBase session diet CA" {
		t.Fatalf("page: %+v", g)
	}
	if g := fetch(dietClient(proxy, pool), origin.URL+"/font.woff2", "font"); g.status != 200 || g.issuer == "OpenBase session diet CA" {
		t.Fatalf("after the page: %+v", g)
	}
	if !e.firstParty("127.0.0.1") {
		t.Fatal("site not recorded")
	}
}

// Third-party ad and tracker hosts are refused at CONNECT, before any
// lookup or dial.
func TestDietRefusesAdHostsAtConnect(t *testing.T) {
	e, proxy, _ := dietProxy(t, &contract.Egress{Allow: []string{"0.0.0.0/0"}, Diet: dietAgent})
	e.lookup = func(context.Context, string) ([]netip.Addr, error) {
		t.Error("looked up an ad host")
		return nil, errors.New("no")
	}
	for _, host := range []string{"doubleclick.net:443", "stats.g.doubleclick.net:443"} {
		raw, err := net.Dial("tcp", proxy.Host)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(raw, "CONNECT "+host+" HTTP/1.1\r\nHost: "+host+"\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(raw), &http.Request{Method: http.MethodConnect})
		_ = raw.Close()
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || resp.Header.Get("X-OpenBase-Diet") != "ads" {
			t.Fatalf("%s: %v", host, resp)
		}
	}
	if blocked, _ := e.dietStats.snapshot(); blocked["ads"] != 2 {
		t.Errorf("blocked %v", blocked)
	}
	// The same host as the page's own site is first-party and not refused.
	e.noteSite("doubleclick.net")
	if e.dietRoute("doubleclick.net:443") != routeFirstParty {
		t.Error("first-party ad host refused")
	}
}

// dietConnect sends one CONNECT through the proxy and returns the answer's
// status and diet reason.
func dietConnect(t *testing.T, proxy *url.URL, host string) (int, string) {
	t.Helper()
	raw, err := net.Dial("tcp", proxy.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close() //nolint:errcheck // test
	_, _ = io.WriteString(raw, "CONNECT "+host+" HTTP/1.1\r\nHost: "+host+"\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(raw), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("%s: %v", host, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("X-OpenBase-Diet")
}

// The egress policy judges an ad host before the diet refuses it, so its
// refusals are reported and offline mode hears of the attempt.
func TestDietAdRefusalKeepsPolicy(t *testing.T) {
	e, proxy, _ := dietProxy(t, &contract.Egress{Allow: []string{"0.0.0.0/0"}, AllowedDomains: []string{"example.com"}, Diet: dietAgent})
	s := &sink{}
	e.report = s.add
	for _, host := range []string{"other.test:443", "doubleclick.net:443", "doubleclick.net:0"} {
		if status, reason := dietConnect(t, proxy, host); status != http.StatusForbidden || reason != "" {
			t.Errorf("%s: %d %q", host, status, reason)
		}
	}
	if got := s.list(); len(got) != 3 {
		t.Errorf("reported %+v", got)
	}
	if blocked, _ := e.dietStats.snapshot(); blocked["ads"] != 0 {
		t.Errorf("diet counted refusals the policy made: %v", blocked)
	}
	var heard []string
	e.onOffline = func(addr string) { heard = append(heard, addr) }
	e.offline.Store(true)
	_, _ = dietConnect(t, proxy, "doubleclick.net:443")
	if len(heard) != 1 {
		t.Errorf("offline heard %v", heard)
	}
}

// Only a page the browser really opens makes its site first-party: not a
// prefetch, a prerender or an iframe.
func TestDietPrefetchDoesNotMakeSiteFirstParty(t *testing.T) {
	origin := dietOrigin(t)
	e, proxy, pool := dietProxy(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent}, pemOf(origin.Certificate()))
	c := dietClient(proxy, pool)
	for _, h := range []map[string]string{
		{"Sec-Fetch-Dest": "document", "Sec-Fetch-Mode": "navigate", "Sec-Purpose": "prefetch"},
		{"Sec-Fetch-Dest": "document", "Sec-Fetch-Mode": "navigate", "Sec-Purpose": "prefetch;prerender"},
		{"Sec-Fetch-Dest": "iframe", "Sec-Fetch-Mode": "navigate"},
		{"Sec-Fetch-Dest": "document", "Sec-Fetch-Mode": "no-cors"},
	} {
		req, _ := http.NewRequest(http.MethodGet, origin.URL+"/", nil)
		for k, v := range h {
			req.Header.Set(k, v)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if e.firstParty("127.0.0.1") {
			t.Fatalf("%v made the site first-party", h)
		}
	}
}

// A hint the page sets itself never reaches the origin or names a capture;
// the proxy's own does.
func TestDietDropsPageShapeHint(t *testing.T) {
	seen := make(chan string, 2)
	origin := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get(shapeHeader)
	}))
	t.Cleanup(origin.Close)
	e, err := newEgress(&contract.Egress{Allow: []string{"127.0.0.0/8"}, Diet: dietAgent})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(origin.URL)
	for _, shape := range []string{"", "9"} {
		r := httptest.NewRequest(http.MethodGet, origin.URL+"/x", nil)
		r.Header.Set(shapeHeader, "1")
		e.dietServe(httptest.NewRecorder(), r, e.rules.Load(), "http", u.Host, http.DefaultTransport, dietStreamWindow, shape, nil)
		if got := <-seen; got != shape {
			t.Errorf("shape %q: origin saw %q", shape, got)
		}
	}
}

func TestTopLevel(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "https://a.test/", nil)
	r.Header.Set("Sec-Fetch-Dest", "document")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	if !topLevel(r) {
		t.Error("navigation not top-level")
	}
	r.Header.Set("Purpose", "prefetch")
	if topLevel(r) {
		t.Error("prefetch counted")
	}
}
