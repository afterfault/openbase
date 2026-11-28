// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/tlsprint"
)

// recConn keeps every byte read from a connection.
type recConn struct {
	net.Conn
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *recConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	c.buf.Write(p[:n])
	c.mu.Unlock()
	return n, err
}

func (c *recConn) bytes() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.buf.Bytes())
}

// recTLS is a server-side TLS connection that keeps the client's
// decrypted bytes.
type recTLS struct {
	*tls.Conn
	raw *recConn
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *recTLS) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	c.buf.Write(p[:n])
	c.mu.Unlock()
	return n, err
}

type chanListener struct {
	ch   chan net.Conn
	addr net.Addr
	done chan struct{}
	once sync.Once
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *chanListener) Addr() net.Addr { return l.addr }

// fingerprint is what one client sent on one connection.
type fingerprint struct {
	hello   *tlsprint.Hello
	preface *tlsprint.Preface
}

type ctxKey struct{}

// captureServer is an HTTPS server (h2 and HTTP/1.1) that records, for each
// connection that asks for path, the client's ClientHello and HTTP/2
// preface.
func captureServer(t *testing.T, host string, cert tls.Certificate, path string) (string, func() []fingerprint) {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	cl := &chanListener{ch: make(chan net.Conn), addr: ln.Addr(), done: make(chan struct{})}
	cfg := &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12}
	var mu sync.Mutex
	var got []fingerprint
	var protos http.Protocols
	protos.SetHTTP1(true)
	protos.SetHTTP2(true)
	srv := &http.Server{Protocols: &protos, ReadHeaderTimeout: 5 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, ctxKey{}, c) },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/gif")
			_, _ = w.Write([]byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"))
			c, _ := r.Context().Value(ctxKey{}).(*recTLS)
			if c == nil || r.URL.Path != path {
				return
			}
			fp := fingerprint{}
			if msg, ok := tlsprint.HelloMessage(c.raw.bytes()); ok {
				fp.hello, _ = tlsprint.ParseClientHello(msg)
			}
			c.mu.Lock()
			b := bytes.Clone(c.buf.Bytes())
			c.mu.Unlock()
			if r.ProtoMajor == 2 {
				fp.preface, _ = tlsprint.ReadPreface(bytes.NewReader(b))
			}
			mu.Lock()
			got = append(got, fp)
			mu.Unlock()
		})}
	go func() { _ = srv.Serve(cl) }()
	go func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				rc := &recConn{Conn: raw}
				tc := tls.Server(rc, cfg)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if tc.HandshakeContext(ctx) != nil {
					_ = raw.Close()
					return
				}
				select {
				case cl.ch <- &recTLS{Conn: tc, raw: rc}:
				case <-cl.done:
					_ = raw.Close()
				}
			}()
		}
	}()
	t.Cleanup(func() { _ = ln.Close(); _ = srv.Close() })
	return "https://" + ln.Addr().String(), func() []fingerprint {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

// sameUrgency drops the request's urgency from a preface identity when the
// HEADERS weight is the one Chromium derives from it. Chromium raises an
// image from u=2 to u=1 once layout puts it in the viewport, so the same
// image goes out at either urgency depending on timing; what must match is
// that the weight follows the urgency the way Chromium's does
// (int(255.9/7*(7-u))+1), and everything else.
func sameUrgency(t *testing.T, lines []string) []string {
	t.Helper()
	var urgency, wi, hi = -1, -1, -1
	weight := 0
	for i, l := range lines {
		if rest, ok := strings.CutPrefix(l, "header priority: u="); ok && rest != "" && rest[0] >= '0' && rest[0] <= '7' {
			urgency, hi = int(rest[0]-'0'), i
		}
		if strings.HasPrefix(l, "priority ") {
			if _, err := fmt.Sscanf(l[strings.LastIndex(l, "weight="):], "weight=%d", &weight); err == nil {
				wi = i
			}
		}
	}
	if urgency < 0 || wi < 0 || weight != int(255.9/7*float32(7-urgency))+1 {
		return lines
	}
	out := slices.Clone(lines)
	out[hi] = "header priority: u=*" + lines[hi][len("header priority: u=")+1:]
	out[wi] = lines[wi][:strings.LastIndex(lines[wi], "weight=")] + "weight=(urgency's)"
	return out
}

// TestFingerprintMatchesChromium checks that an origin the diet
// intercepts sees the handshake of the Chromium in the image: the full
// ClientHello (JA4 included) and the HTTP/2 SETTINGS, window, priority and
// header order are compared with what the same Chromium sends with no
// diet, and any identifying difference fails.
func TestFingerprintMatchesChromium(t *testing.T) {
	network := "openbase-fp-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=fingerprint", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	other := network + "-b"
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=fingerprint", other)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", other).Run() })
	gw2 := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", other)
	caPEM, cert := dietCA(t, gw, gw2)
	// The page is first-party and goes direct; the image is on another
	// host, so the diet intercepts it.
	capture, captures := captureServer(t, gw2, cert, "/p.gif")
	page := pageServer(t, gw, cert, `<!doctype html><title>fp</title><img id="i" src="`+capture+`/p.gif">`)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32,"+gw2+"/32")
	f := newStackOn(t, network)
	caID := f.uploadCA(t, caPEM)

	want := chromiumMajor(t)
	byDiet := map[string]fingerprint{}
	for i, diet := range []string{"off", "agent"} {
		v, _ := json.Marshal(map[string]any{"browserSettings": map[string]any{"diet": diet}, "proxySettings": map[string]any{"caCertificates": []string{caID}}})
		b := f.create(t, f.key, string(v))
		c := dial(t, b.ConnectURL)
		var ver struct{ Product string }
		cdp(t, c, "Browser.getVersion", map[string]any{}, "", &ver)
		if !strings.Contains(ver.Product, "/"+want+".") {
			t.Fatalf("image runs %s, Dockerfile pins Chromium %s", ver.Product, want)
		}
		before := len(captures())
		s := openPage(t, c)
		raw, msg := cdpTry(t, c, 10+10*i, "Page.navigate", map[string]any{"url": page + "/?" + diet}, s)
		if msg != "" {
			t.Fatalf("%s: navigate: %s %s", diet, msg, raw)
		}
		deadline := time.Now().Add(20 * time.Second)
		for len(captures()) == before && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
		}
		got := captures()
		if len(got) == before {
			t.Fatalf("%s: the image never reached the capture server", diet)
		}
		fp := got[before]
		if fp.hello == nil || fp.preface == nil {
			t.Fatalf("%s: incomplete capture (hello %v, h2 %v)", diet, fp.hello != nil, fp.preface != nil)
		}
		byDiet[diet] = fp
		f.release(t, f.key, b.ID)
	}
	off, agent := byDiet["off"], byDiet["agent"]
	report := func(name string, a, b []string) {
		var d []string
		for _, l := range a {
			if !slices.Contains(b, l) {
				d = append(d, "- "+l)
			}
		}
		for _, l := range b {
			if !slices.Contains(a, l) {
				d = append(d, "+ "+l)
			}
		}
		if len(d) > 0 {
			t.Errorf("%s differs between Chromium (-) and the diet's origin connection (+):\n%s", name, strings.Join(d, "\n"))
		}
	}
	t.Logf("chromium: %s %s", off.hello.JA4(), off.preface.Akamai())
	t.Logf("diet:     %s %s", agent.hello.JA4(), agent.preface.Akamai())
	report("ClientHello", off.hello.Identity(), agent.hello.Identity())
	report("HTTP/2 preface", sameUrgency(t, off.preface.Identity()), sameUrgency(t, agent.preface.Identity()))
	if out := os.Getenv("OPENBASE_FINGERPRINT_OUT"); out != "" {
		b, _ := json.MarshalIndent(map[string]any{"chromium": map[string]any{"hello": off.hello.Identity(), "h2": off.preface.Identity()},
			"diet": map[string]any{"hello": agent.hello.Identity(), "h2": agent.preface.Identity()}}, "", "  ")
		_ = os.WriteFile(out, b, 0o600)
	}
}

// chromiumMajor is the Chromium major the browser image pins.
func chromiumMajor(t *testing.T) string {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(here), "..", "..", "images", "browser", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^ARG CHROMIUM=(\d+)\.`).FindSubmatch(b)
	if m == nil {
		t.Fatal("the image pins no Chromium version")
	}
	return string(m[1])
}

// pageServer serves html at / over HTTPS.
func pageServer(t *testing.T, host string, cert tls.Certificate, html string) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, html)
		})}
	go func() { _ = srv.ServeTLS(ln, "", "") }()
	t.Cleanup(func() { _ = srv.Close() })
	return "https://" + ln.Addr().String()
}
