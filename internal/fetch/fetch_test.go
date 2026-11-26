// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package fetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/netguard"
)

func fetcher(t *testing.T, allow ...string) *Fetcher {
	t.Helper()
	g, err := netguard.New(allow)
	if err != nil {
		t.Fatal(err)
	}
	return &Fetcher{Guard: g, MaxBytes: 1 << 10}
}

func request(t *testing.T, raw string) Request {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return Request{URL: u, Format: "raw", Timeout: 5 * time.Second, AllowRedirects: true}
}

func status(t *testing.T, err error) int {
	t.Helper()
	var fe *Error
	if !errors.As(err, &fe) {
		t.Fatalf("want a fetch error, got %v", err)
	}
	return fe.Status
}

func TestHTTPFetch(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/page", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Test", "yes")
		_, _ = w.Write([]byte("<h1>Title</h1><p>Body <a href=\"/x\">x</a></p>"))
	})
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/page", http.StatusFound) })
	mux.HandleFunc("/loop-a", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/loop-b", http.StatusFound) })
	mux.HandleFunc("/loop-b", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/loop-a", http.StatusFound) })
	mux.HandleFunc("/big", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(strings.Repeat("a", 4<<10))) })
	mux.HandleFunc("/slow", func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	mux.HandleFunc("/metadata", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	})
	mux.HandleFunc("/png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte{0x89, 'P', 'N', 'G', 0xff})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	f := fetcher(t, "127.0.0.0/8")
	ctx := context.Background()

	r, err := f.HTTP(ctx, request(t, srv.URL+"/moved"))
	if err != nil {
		t.Fatal(err)
	}
	if r.StatusCode != 200 || r.URL != srv.URL+"/page" || r.Headers["x-test"] != "yes" || !strings.Contains(r.Content, "<h1>Title</h1>") || r.Encoding != "utf-8" {
		t.Fatalf("unexpected result %+v", r)
	}
	md := request(t, srv.URL+"/page")
	md.Format = "markdown"
	if r, err = f.HTTP(ctx, md); err != nil || !strings.Contains(r.Content, "# Title") || !strings.Contains(r.Content, "[x]("+srv.URL+"/x)") {
		t.Fatalf("markdown: %v %+v", err, r)
	}
	noFollow := request(t, srv.URL+"/moved")
	noFollow.AllowRedirects = false
	if r, err = f.HTTP(ctx, noFollow); err != nil || r.StatusCode != 302 || r.Headers["location"] != "/page" {
		t.Fatalf("allowRedirects false: %v %+v", err, r)
	}
	if r, err = f.HTTP(ctx, request(t, srv.URL+"/png")); err != nil || r.Encoding != "base64" {
		t.Fatalf("binary: %v %+v", err, r)
	}

	if _, err = f.HTTP(ctx, request(t, srv.URL+"/loop-a")); status(t, err) != 502 || !strings.Contains(err.Error(), "loop") {
		t.Fatalf("redirect loop: %v", err)
	}
	if _, err = f.HTTP(ctx, request(t, srv.URL+"/big")); status(t, err) != 502 || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("oversized body: %v", err)
	}
	slow := request(t, srv.URL+"/slow")
	slow.Timeout = 300 * time.Millisecond
	start := time.Now()
	if _, err = f.HTTP(ctx, slow); status(t, err) != 504 || time.Since(start) > 3*time.Second {
		t.Fatalf("timeout: %v after %s", err, time.Since(start))
	}
	if _, err = f.HTTP(ctx, request(t, srv.URL+"/metadata")); status(t, err) != 400 {
		t.Fatalf("redirect to metadata address: %v", err)
	}
}

func TestBlockedAddresses(t *testing.T) {
	f := fetcher(t)
	ctx := context.Background()
	for _, raw := range []string{"http://169.254.169.254/latest/meta-data/", "http://10.0.0.1/", "http://127.0.0.1:8080/v1/sessions", "http://[::1]/", "http://192.168.1.1/", "http://localhost/"} {
		u, _ := url.Parse(raw)
		if err := f.CheckTarget(ctx, u); status(t, err) != 400 {
			t.Errorf("%s: %v", raw, err)
		}
		if _, err := f.HTTP(ctx, request(t, raw)); status(t, err) != 400 {
			t.Errorf("%s fetched: %v", raw, err)
		}
	}
	u, _ := url.Parse("file:///etc/passwd")
	if err := f.CheckTarget(ctx, u); status(t, err) != 400 {
		t.Errorf("file URL: %v", err)
	}
}

// A redirect is checked against the address policy even when a trusted pool
// proxy, which the guard does not dial through, carries the request.
func TestRedirectThroughTrustedProxyIsGuarded(t *testing.T) {
	var leaked atomic.Bool
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Hostname() {
		case "public.test":
			http.Redirect(w, r, "http://metadata.test/latest/meta-data/", http.StatusFound)
		case "ok.test":
			http.Redirect(w, r, "http://public.test/page", http.StatusFound)
		default:
			leaked.Store(true)
			_, _ = w.Write([]byte("instance secrets"))
		}
	}))
	defer proxy.Close()
	f := fetcher(t)
	f.Guard.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		return map[string][]netip.Addr{
			"public.test":   {netip.MustParseAddr("93.184.216.34")},
			"ok.test":       {netip.MustParseAddr("93.184.216.35")},
			"metadata.test": {netip.MustParseAddr("169.254.169.254")},
		}[host], nil
	}
	req := request(t, "http://ok.test/start")
	req.Routes = []contract.ProxyRoute{{Server: proxy.URL, Trusted: true}}
	_, err := f.HTTP(context.Background(), req)
	if status(t, err) != 400 || leaked.Load() {
		t.Fatalf("redirect to a metadata address: err %v, proxied %v", err, leaked.Load())
	}
}
