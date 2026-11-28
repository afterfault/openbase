// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"image"
	"image/color"
	"image/png"
	"io"
	"math/big"
	mrand "math/rand/v2"
	"mime/multipart"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
)

// dietCA makes a CA and a certificate for ips signed by it; the session
// trusts the CA through proxySettings.caCertificates, as a customer with a
// private CA would.
func dietCA(t *testing.T, ips ...string) (string, tls.Certificate) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "diet test CA"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ = x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	var addrs []net.IP
	for _, ip := range ips {
		addrs = append(addrs, net.ParseIP(ip))
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: ips[0]}, IPAddresses: addrs,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})), tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func pngOf(t *testing.T, side int, noise bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	for i := range img.Pix {
		img.Pix[i] = 200
		if noise {
			img.Pix[i] = byte(mrand.IntN(256))
		}
	}
	img.Set(0, 0, color.RGBA{1, 2, 3, 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// dietSite serves an HTTPS page on host with a stylesheet, a web font, a
// small and a large image and a video from cdn, a second host (a third
// party: the diet goes direct to the page's own site), and counts requests
// per path.
func dietSite(t *testing.T, host, cdn string, cert tls.Certificate) (string, func(string) int64) {
	t.Helper()
	small, large := pngOf(t, 2, false), pngOf(t, 400, true)
	var mu sync.Mutex
	hits := map[string]int64{}
	mux := http.NewServeMux()
	serve := func(ct string, b []byte, cache bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits[r.URL.Path]++
			mu.Unlock()
			w.Header().Set("Content-Type", ct)
			if cache {
				w.Header().Set("Cache-Control", "max-age=3600")
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(b)))
			_, _ = w.Write(b)
		}
	}
	res, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(cdn, "0"))
	if err != nil {
		t.Fatal(err)
	}
	r := "https://" + res.Addr().String()
	mux.HandleFunc("/", serve("text/html", []byte(`<!doctype html><title>Diet</title><link rel="stylesheet" href="`+r+`/s.css">
<p id="t">hello diet</p><img id="small" src="`+r+`/small.png"><img id="big" src="`+r+`/big.png"><video src="`+r+`/clip.mp4" autoplay muted></video>`), false))
	mux.HandleFunc("/s.css", serve("text/css", []byte("@font-face{font-family:X;src:url(/f.woff2)} p{font-family:X}"), true))
	mux.HandleFunc("/small.png", serve("image/png", small, true))
	mux.HandleFunc("/big.png", serve("image/png", large, true))
	mux.HandleFunc("/f.woff2", serve("font/woff2", make([]byte, 30<<10), true))
	mux.HandleFunc("/clip.mp4", serve("video/mp4", make([]byte, 200<<10), true))
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}}
	go func() { _ = srv.ServeTLS(ln, "", "") }()
	go func() { _ = srv.ServeTLS(res, "", "") }()
	t.Cleanup(func() { _ = srv.Close() })
	return "https://" + ln.Addr().String(), func(p string) int64 {
		mu.Lock()
		defer mu.Unlock()
		return hits[p]
	}
}

// uploadCA stores caPEM in the project and returns its ID.
func (f *stack) uploadCA(t *testing.T, caPEM string) string {
	t.Helper()
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	part, err := m.CreateFormFile("file", "ca.pem")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(part, caPEM)
	_ = m.Close()
	var c struct{ ID string }
	f.call(t.Context(), "POST", "/v1/certificates", f.key, &body, map[string]string{"Content-Type": m.FormDataContentType()}).expect(t, 200, &c)
	return c.ID
}

// connectProxy is a customer's own HTTP CONNECT proxy.
func connectProxy(t *testing.T, host string) (string, *atomic.Int64) {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var connects atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close() //nolint:errcheck // test
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil || req.Method != http.MethodConnect {
					return
				}
				target, err := net.Dial("tcp", req.Host)
				if err != nil {
					_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
					return
				}
				defer target.Close() //nolint:errcheck // test
				connects.Add(1)
				_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
				go func() { _, _ = io.Copy(target, br) }()
				_, _ = io.Copy(c, target)
			}()
		}
	}()
	return "http://" + ln.Addr().String(), &connects
}

type dietPage struct {
	Title, Text string
	Small, Big  int
}

// loadDietPage navigates to url and waits for the load event.
func loadDietPage(t *testing.T, c *websocket.Conn, session, url string, id int) dietPage {
	t.Helper()
	raw, msg := cdpTry(t, c, id, "Page.navigate", map[string]any{"url": url}, session)
	var nav struct{ ErrorText string }
	_ = json.Unmarshal(raw, &nav)
	if msg != "" || nav.ErrorText != "" {
		t.Fatalf("navigate %s: %s %s", url, msg, nav.ErrorText)
	}
	js := `new Promise((done, fail) => { const t0 = Date.now(); const tick = () => document.readyState === "complete" && document.getElementById("big") ?
	  done(JSON.stringify({title: document.title, text: document.getElementById("t").innerText, small: document.getElementById("small").naturalWidth, big: document.getElementById("big").naturalWidth})) :
	  Date.now() - t0 > 20000 ? fail(new Error("page did not load")) : setTimeout(tick, 50); tick() })`
	var p dietPage
	if err := json.Unmarshal([]byte(evaluate(t, c, id+1, session, js)), &p); err != nil {
		t.Fatalf("page state: %v", err)
	}
	return p
}

type bandwidthView struct {
	EgressBytes, ProxyBytes int64
	Diet                    *struct {
		Mode         string
		Blocked      map[string]int64
		AbortedBytes int64
		Passthrough  int64
	}
}

// waitBandwidth polls the bandwidth endpoint until ok accepts it (the agent
// reports every 10 seconds).
func (f *stack) waitBandwidth(t *testing.T, id string, ok func(bandwidthView) bool) bandwidthView {
	t.Helper()
	var v bandwidthView
	for deadline := time.Now().Add(25 * time.Second); ; time.Sleep(time.Second) {
		v = bandwidthView{}
		f.json(t.Context(), "GET", "/v1/x/sessions/"+id+"/bandwidth", f.key, "").expect(t, 200, &v)
		if ok(v) {
			return v
		}
		if time.Now().After(deadline) {
			t.Fatalf("bandwidth never matched: %+v %+v", v, v.Diet)
		}
	}
}

func TestDiet(t *testing.T) {
	network := "openbase-diet-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=diet", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	// A second bridge gives the host a second address for the page's
	// third-party resources.
	other := network + "-b"
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=diet", other)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", other).Run() })
	cdn := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", other)
	caPEM, cert := dietCA(t, gw, cdn)
	site, hits := dietSite(t, gw, cdn, cert)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32,"+cdn+"/32")
	f := newStackOn(t, network)
	caID := f.uploadCA(t, caPEM)
	body := func(settings map[string]any) string {
		b, _ := json.Marshal(map[string]any{"browserSettings": settings, "proxySettings": map[string]any{"caCertificates": []string{caID}}})
		return string(b)
	}

	t.Run("agent diet blocks fonts, media and large images and keeps the HTTP cache", func(t *testing.T) {
		b := f.create(t, f.key, body(map[string]any{"diet": "agent"}))
		c := dial(t, b.ConnectURL)
		s := openPage(t, c)
		p := loadDietPage(t, c, s, site+"/", 10)
		if p.Title != "Diet" || p.Text != "hello diet" || p.Small != 2 || p.Big != 0 {
			t.Fatalf("page under the diet: %+v", p)
		}
		if hits("/f.woff2") != 0 || hits("/clip.mp4") != 0 || hits("/s.css") != 1 || hits("/small.png") != 1 {
			t.Fatalf("origin hits: font %d video %d css %d small %d", hits("/f.woff2"), hits("/clip.mp4"), hits("/s.css"), hits("/small.png"))
		}
		// A second page view takes the stylesheet and the small image from
		// Chromium's disk cache: the interceptor does not disable caching.
		if p := loadDietPage(t, c, s, site+"/?again", 20); p.Title != "Diet" || p.Small != 2 {
			t.Fatalf("second load: %+v", p)
		}
		if hits("/s.css") != 1 || hits("/small.png") != 1 {
			t.Fatalf("cached resources were fetched again: css %d small %d", hits("/s.css"), hits("/small.png"))
		}
		v := f.waitBandwidth(t, b.ID, func(v bandwidthView) bool {
			return v.Diet != nil && v.Diet.Blocked["font"] > 0 && v.Diet.Blocked["media"] > 0 && v.Diet.Blocked["large-image"] > 0
		})
		// The origin connection grants Chromium's own HTTP/2 stream window
		// (6 MiB), so none of the cut image counts as not fetched.
		if v.Diet.Mode != "agent" || v.EgressBytes == 0 || v.ProxyBytes != 0 {
			t.Fatalf("bandwidth %+v %+v", v, v.Diet)
		}
		f.release(t, f.key, b.ID)
	})

	t.Run("diet off leaves every resource alone", func(t *testing.T) {
		fonts := hits("/f.woff2")
		b := f.create(t, f.key, body(map[string]any{}))
		c := dial(t, b.ConnectURL)
		p := loadDietPage(t, c, openPage(t, c), site+"/", 10)
		if p.Title != "Diet" || p.Small != 2 || p.Big != 400 || hits("/f.woff2") != fonts+1 {
			t.Fatalf("page without a diet: %+v, font hits %d", p, hits("/f.woff2"))
		}
		v := f.waitBandwidth(t, b.ID, func(v bandwidthView) bool { return v.EgressBytes > 400*400 })
		if v.Diet != nil {
			t.Fatalf("diet stats without a diet: %+v", v.Diet)
		}
		f.release(t, f.key, b.ID)
	})

	t.Run("customer proxy, with and without a diet", func(t *testing.T) {
		proxy, connects := connectProxy(t, gw)
		for _, diet := range []string{"off", "agent"} {
			before := connects.Load()
			b := f.create(t, f.key, func() string {
				v, _ := json.Marshal(map[string]any{"browserSettings": map[string]any{"diet": diet},
					"proxies":       []map[string]string{{"type": "external", "server": proxy}},
					"proxySettings": map[string]any{"caCertificates": []string{caID}}})
				return string(v)
			}())
			c := dial(t, b.ConnectURL)
			p := loadDietPage(t, c, openPage(t, c), site+"/?proxy="+diet, 10)
			if p.Title != "Diet" || p.Small != 2 || (diet == "agent") != (p.Big == 0) {
				t.Fatalf("%s: page via the customer proxy: %+v", diet, p)
			}
			if connects.Load() == before {
				t.Fatalf("%s: the customer proxy saw no CONNECT", diet)
			}
			v := f.waitBandwidth(t, b.ID, func(v bandwidthView) bool { return v.ProxyBytes > 0 })
			if v.EgressBytes < v.ProxyBytes {
				t.Fatalf("%s: egress %d < proxy %d", diet, v.EgressBytes, v.ProxyBytes)
			}
			f.release(t, f.key, b.ID)
		}
	})

	t.Run("diet keeps private ranges and metadata blocked", func(t *testing.T) {
		b := f.create(t, f.key, body(map[string]any{"diet": "agent"}))
		c := dial(t, b.ConnectURL)
		s := openPage(t, c)
		for i, target := range []string{"https://169.254.169.254/latest/meta-data/", "http://169.254.169.254/latest/meta-data/",
			"https://10.255.255.1/", "http://192.168.255.1/", "http://[fd00::1]/"} {
			raw, msg := cdpTry(t, c, 100+2*i, "Page.navigate", map[string]any{"url": target}, s)
			var nav struct{ ErrorText string }
			_ = json.Unmarshal(raw, &nav)
			if msg != "" || nav.ErrorText != "" {
				continue // refused at the proxy: a network error
			}
			// Plain HTTP is answered by the proxy itself with an error page.
			status := evaluate(t, c, 101+2*i, s, `new Promise(done => { const t0 = Date.now(); const tick = () => document.readyState === "complete" || Date.now() - t0 > 10000 ? done(String((performance.getEntriesByType("navigation")[0] || {}).responseStatus || 0)) : setTimeout(tick, 50); tick() })`)
			if n, _ := strconv.Atoi(status); n < 400 {
				t.Fatalf("%s reached with a diet: status %s", target, status)
			}
		}
		f.release(t, f.key, b.ID)
	})

	t.Run("invalid diet is refused", func(t *testing.T) {
		r := f.json(t.Context(), "POST", "/v1/sessions", f.key, `{"browserSettings":{"diet":"lite"}}`)
		if r.status != 400 || !strings.Contains(string(r.data), "diet") {
			t.Fatalf("status %d %s", r.status, r.data)
		}
	})
}
