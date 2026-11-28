// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

func digest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func TestPlanSelfConnect(t *testing.T) {
	key := digest("k")
	for _, tc := range []struct {
		name, url, addr string
		flags           []string
		tls             bool
		err             error
	}{
		{name: "loopback ws", url: "ws://127.0.0.1:8080", addr: "127.0.0.1:8080"},
		{name: "loopback v6", url: "ws://[::1]:8080", addr: "[::1]:8080"},
		{name: "hostname ws default port", url: "ws://openbase.internal", addr: "127.0.0.1:80", flags: []string{"--host-resolver-rules=MAP openbase.internal 127.0.0.1"}},
		{name: "hostname wss", url: "wss://connect.example.com/x", addr: "127.0.0.1:443", tls: true},
		{name: "non-loopback IP", url: "ws://10.0.0.5:8080", err: errSelfConnectUnsupported},
		{name: "agent port", url: "ws://127.0.0.1:9223", err: errSelfConnectUnsupported},
		{name: "debug port", url: "ws://localhost:9222", err: errSelfConnectUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := planSelfConnect(&contract.SelfConnect{ConnectURL: tc.url, SigningKeySHA256: key})
			if tc.err != nil {
				if !errors.Is(err, tc.err) {
					t.Fatalf("got %v, want %v", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if p.addr != tc.addr {
				t.Fatalf("addr %q, want %q", p.addr, tc.addr)
			}
			if !tc.tls {
				if p.tls != nil || strings.Join(p.flags, " ") != strings.Join(tc.flags, " ") {
					t.Fatalf("flags %q tls %v", p.flags, p.tls != nil)
				}
				return
			}
			if p.tls == nil || len(p.flags) != 2 {
				t.Fatalf("wss plan: flags %q", p.flags)
			}
			leaf := p.tls.Certificates[0].Leaf
			sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
			if p.flags[1] != "--ignore-certificate-errors-spki-list="+base64.StdEncoding.EncodeToString(sum[:]) {
				t.Fatalf("pin flag %q does not match the served certificate", p.flags[1])
			}
			if err := leaf.VerifyHostname("connect.example.com"); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, bad := range []contract.SelfConnect{
		{ConnectURL: "http://127.0.0.1:8080", SigningKeySHA256: key},
		{ConnectURL: "ws://127.0.0.1:8080", SigningKeySHA256: "abc"},
	} {
		if _, err := planSelfConnect(&bad); err == nil || errors.Is(err, errSelfConnectUnsupported) {
			t.Fatalf("%+v: want a configuration error, got %v", bad, err)
		}
	}
}

func TestSelfConnectAuth(t *testing.T) {
	p, err := planSelfConnect(&contract.SelfConnect{ConnectURL: "ws://127.0.0.1:8080", SigningKeySHA256: digest("right")})
	if err != nil {
		t.Fatal(err)
	}
	a := &api{}
	for _, tc := range []struct {
		query  string
		status int
	}{
		{"", http.StatusUnauthorized},
		{"?signingKey=wrong", http.StatusUnauthorized},
		{"?apiKey=right", http.StatusUnauthorized},
		// The key is right but Chromium is not ready yet.
		{"?signingKey=right", http.StatusServiceUnavailable},
	} {
		w := httptest.NewRecorder()
		p.handle(w, httptest.NewRequest(http.MethodGet, "/"+tc.query, nil), a)
		if w.Code != tc.status {
			t.Fatalf("%q: status %d, want %d", tc.query, w.Code, tc.status)
		}
	}
}
