// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/store"
)

func TestStateCreateOptions(t *testing.T) {
	var req createRequest
	if err := json.Unmarshal([]byte(`{"browserSettings":{"context":{"id":"c1","persist":true}},"proxySettings":{"caCertificates":["a","b"]}}`), &req); err != nil {
		t.Fatal(err)
	}
	p, err := req.params(config.Config{}, store.Project{}, nil, nil)
	if err != nil || p.ContextID != "c1" || !p.ContextPersist || len(p.CACertificates) != 2 {
		t.Fatalf("got %+v, %v", p, err)
	}
	for _, body := range []string{
		`{"browserSettings":{"context":{"persist":true}}}`,
		`{"proxySettings":{"caCertificates":["a","a"]}}`,
		`{"proxySettings":{"caCertificates":[""]}}`,
	} {
		var req createRequest
		if err := json.Unmarshal([]byte(body), &req); err != nil {
			t.Fatal(err)
		}
		if _, err := req.params(config.Config{}, store.Project{}, nil, nil); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}

func TestUploadName(t *testing.T) {
	for in, want := range map[string]string{"a.txt": "a.txt", "dir/a.txt": "a.txt", "C:\\x\\b.pdf": "b.pdf", "../../etc/passwd": "passwd"} {
		if got, ok := uploadName(in); !ok || got != want {
			t.Errorf("uploadName(%q) = %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{"", ".", "..", "/", "a\x00b", strings.Repeat("a", 256)} {
		if _, ok := uploadName(in); ok {
			t.Errorf("uploadName accepted %q", in)
		}
	}
}

func certificate(t *testing.T, ca bool) []byte {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, NotBefore: time.Now(),
		NotAfter: time.Now().Add(time.Hour), IsCA: ca, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func TestParseCertificate(t *testing.T) {
	ca := certificate(t, true)
	pemCA := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca})
	for _, ok := range [][]byte{ca, pemCA} {
		if text, err := parseCertificate(ok); err != nil || !strings.HasPrefix(text, "-----BEGIN CERTIFICATE-----") {
			t.Errorf("rejected a CA certificate: %v", err)
		}
	}
	leaf := certificate(t, false)
	key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1}})
	for _, bad := range [][]byte{leaf, key, []byte("junk"), append(pemCA, pemCA...)} {
		if _, err := parseCertificate(bad); err == nil {
			t.Error("accepted an invalid certificate upload")
		}
	}
}
