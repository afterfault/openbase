//go:build integration

// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestStealthPresentsAsWindowsChrome: a stealth session tells a site it is
// Chrome on Windows everywhere a site can read the platform: the
// User-Agent and Sec-CH-UA-Platform headers, navigator.userAgent,
// navigator.platform and navigator.userAgentData (with its high-entropy
// platform version). An automation session still says Linux.
func TestStealthPresentsAsWindowsChrome(t *testing.T) {
	network := "openbase-stealthid-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=stealthid", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	caPEM, cert := dietCA(t, gw)
	var mu sync.Mutex
	seen := map[string]http.Header{}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(gw, "0"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen[r.URL.RawQuery] = r.Header.Clone()
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, "<!doctype html><title>id</title>")
		})}
	go func() { _ = srv.ServeTLS(ln, "", "") }()
	t.Cleanup(func() { _ = srv.Close() })
	page := "https://" + ln.Addr().String() + "/"
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	f := newStackOn(t, network)
	caID := f.uploadCA(t, caPEM)

	type identity struct {
		UA, Platform, CHPlatform, CHVersion string
	}
	read := func(stealth bool) (identity, http.Header) {
		v, _ := json.Marshal(map[string]any{"browserSettings": map[string]any{"stealth": stealth}, "proxySettings": map[string]any{"caCertificates": []string{caID}}})
		b := f.create(t, f.key, string(v))
		defer f.release(t, f.key, b.ID)
		c := dial(t, b.ConnectURL)
		s := openPage(t, c)
		query := fmt.Sprint(stealth)
		if raw, msg := cdpTry(t, c, 10, "Page.navigate", map[string]any{"url": page + "?" + query}, s); msg != "" {
			t.Fatalf("navigate: %s %s", msg, raw)
		}
		var got identity
		deadline := time.Now().Add(20 * time.Second)
		for {
			var r struct{ Result struct{ Value identity } }
			cdp(t, c, "Runtime.evaluate", map[string]any{"returnByValue": true, "awaitPromise": true,
				"expression": "(async () => { const d = navigator.userAgentData; const h = d ? await d.getHighEntropyValues(['platformVersion']) : {}; return {UA: navigator.userAgent, Platform: navigator.platform, CHPlatform: d ? d.platform : '', CHVersion: h.platformVersion || ''}; })()"}, s, &r)
			got = r.Result.Value
			mu.Lock()
			h := seen[query]
			mu.Unlock()
			if (h != nil && got.UA != "") || time.Now().After(deadline) {
				return got, h
			}
			time.Sleep(200 * time.Millisecond)
		}
	}

	id, h := read(true)
	t.Logf("stealth: %+v; headers: UA %q, platform %q", id, h.Get("User-Agent"), h.Get("Sec-CH-UA-Platform"))
	if !strings.Contains(id.UA, "(Windows NT 10.0; Win64; x64)") || id.Platform != "Win32" || id.CHPlatform != "Windows" || id.CHVersion != "19.0.0" {
		t.Errorf("stealth page reads %+v, want Chrome on Windows", id)
	}
	if h == nil || h.Get("User-Agent") != id.UA || h.Get("Sec-CH-UA-Platform") != "\"Windows\"" {
		t.Errorf("stealth request headers: User-Agent %q, Sec-CH-UA-Platform %q", h.Get("User-Agent"), h.Get("Sec-CH-UA-Platform"))
	}
	if strings.Contains(id.UA, "Linux") || strings.Contains(id.UA, "Headless") {
		t.Errorf("stealth user agent still names %q", id.UA)
	}

	id, _ = read(false)
	t.Logf("automation: %+v", id)
	if !strings.Contains(id.UA, "Linux") {
		t.Errorf("an automation session changed its platform: %+v", id)
	}
}
