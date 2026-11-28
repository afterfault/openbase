// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/verify"
)

func verifyExit(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	err := run(t.Context(), append([]string{"verify"}, args...), &out)
	var ee *exitError
	switch {
	case err == nil:
		return 0, out.String()
	case errors.As(err, &ee):
		return ee.code, out.String() + ee.msg
	default:
		return -1, err.Error()
	}
}

func checkFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "check.yml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The exit statuses that don't need a running server.
func TestVerifyExitCodes(t *testing.T) {
	t.Setenv("OPENBASE_URL", "http://127.0.0.1:1")
	t.Setenv("OPENBASE_API_KEY", "ob_test_not_a_real_key_000000")
	good := checkFile(t, "name: a\nurl: http://127.0.0.1:1/\nsteps: [{goto: /}]")
	sha := []string{"--sha", "0123456789abcdef0123456789abcdef01234567"}
	out := filepath.Join(t.TempDir(), "proof")
	for name, tc := range map[string]struct {
		args []string
		code int
	}{
		"no check file":         {nil, verifyUsageOK},
		"two check files":       {append([]string{good, checkFile(t, "name: b\nurl: http://127.0.0.1:1/\nsteps: [{goto: /}]"), "--out", out}, sha...), verifyNoRun},
		"bad parallel":          {append([]string{good, "--parallel", "0"}, sha...), verifyUsageOK},
		"bad fork-from":         {append([]string{good, "--fork-from", "x;y"}, sha...), verifyUsageOK},
		"unknown flag":          {[]string{good, "--nope"}, verifyUsageOK},
		"missing file":          {[]string{filepath.Join(t.TempDir(), "missing.yml")}, verifyUsageOK},
		"invalid check":         {[]string{checkFile(t, "name: a\nsteps: [{goto: /, click: x}]")}, verifyUsageOK},
		"scripts not allowed":   {append([]string{checkFile(t, "name: a\nurl: http://x.test/\nsteps: [{script: {run: [true]}}]")}, sha...), verifyUsageOK},
		"env not allowed":       {append([]string{checkFile(t, "name: a\nurl: http://x.test/\nsteps: [{fill: {selector: '#a', env: HOME}}]")}, sha...), verifyUsageOK},
		"env allowed, unset":    {append([]string{good, "--env", "OPENBASE_VERIFY_UNSET_X"}, sha...), verifyUsageOK},
		"other origin":          {append([]string{checkFile(t, "name: a\nurl: http://x.test/\nsteps: [{goto: 'http://y.test/'}]")}, sha...), verifyUsageOK},
		"bad allow-origin":      {append([]string{good, "--allow-origin", "https://*.x.test"}, sha...), verifyUsageOK},
		"bad sha":               {[]string{good, "--sha", "HEAD; rm -rf /"}, verifyUsageOK},
		"no url":                {append([]string{checkFile(t, "name: a\nsteps: [{goto: /}]")}, sha...), verifyUsageOK},
		"server unreachable":    {append([]string{good, "--out", out}, sha...), verifyNoRun},
		"comment without proof": {[]string{"comment", "--id", "x"}, verifyUsageOK},
		"sha longer than 40":    {[]string{good, "--sha", strings.Repeat("ab", 32), "--out", out}, verifyUsageOK},
		"no-proof comment, 1":   {[]string{"comment", "--id", "x", "--exit-code", "1", "--sha", "0123456"}, verifyUsageOK},
		"no-proof, bad sha":     {[]string{"comment", "--id", "x", "--exit-code", "3", "--sha", "HEAD"}, verifyUsageOK},
		"no-proof and --proof":  {[]string{"comment", "--id", "x", "--exit-code", "3", "--sha", "0123456", "--proof", "."}, verifyUsageOK},
	} {
		t.Run(name, func(t *testing.T) {
			code, msg := verifyExit(t, tc.args...)
			if code != tc.code {
				t.Fatalf("exit %d, want %d: %s", code, tc.code, msg)
			}
			if strings.Contains(msg, "ob_test_not_a_real_key") {
				t.Fatalf("the API key is in the output: %s", msg)
			}
		})
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a run that could not start left a proof folder")
	}
	// --json reports failures as JSON too.
	code, msg := verifyExit(t, append([]string{good, "--json", "--out", out}, sha...)...)
	var r struct {
		OK       bool   `json:"ok"`
		ExitCode int    `json:"exitCode"`
		Error    string `json:"error"`
	}
	if code != verifyNoRun || json.Unmarshal([]byte(strings.SplitN(msg, "\n", 2)[0]), &r) != nil || r.OK || r.ExitCode != verifyNoRun || r.Error == "" {
		t.Fatalf("--json failure: %d %s", code, msg)
	}
	// An existing --out is never written into.
	if err := os.Mkdir(out, 0o750); err != nil {
		t.Fatal(err)
	}
	if code, msg := verifyExit(t, append([]string{good, "--out", out}, sha...)...); code != verifyNoRun || !strings.Contains(msg, "exists") {
		t.Fatalf("existing --out: %d %s", code, msg)
	}
}

// A run that wrote no proof still replaces the earlier comment, so a stale
// "passed" never stays on the pull request.
func TestVerifyCommentNoProof(t *testing.T) {
	for _, code := range []string{"2", "3", "4"} {
		c, md := verifyExit(t, "comment", "--id", "dogfood", "--exit-code", code, "--sha", "0123456789ABCDEF0123456789abcdef01234567")
		if c != 0 || !strings.HasPrefix(md, "<!-- openbase-verify:dogfood -->\n") || !strings.Contains(md, "no proof (exit "+code+")") ||
			!strings.Contains(md, "0123456789ab") || strings.Contains(md, "passed") {
			t.Fatalf("exit %d:\n%s", c, md)
		}
	}
}

// signedProof writes a one-file proof whose manifest is signed with priv.
func signedProof(t *testing.T, priv ed25519.PrivateKey) string {
	t.Helper()
	dir := t.TempDir()
	png := []byte("not really a png")
	if err := os.WriteFile(filepath.Join(dir, "home.png"), png, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(png)
	manifest := []byte(`{"signed":"manifest.sig.json","digests":{"home.png":"sha256:` + hex.EncodeToString(sum[:]) + `"}}`)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	sig, err := verify.Ed25519Signer{Key: priv}.Sign(t.Context(), manifest)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(sig)
	if err := os.WriteFile(filepath.Join(dir, verify.SignatureFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCheckProofPublicKey(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	other, _, _ := ed25519.GenerateKey(nil)
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	keys := t.TempDir()
	pemKey := filepath.Join(keys, "pub.pem")
	rawKey := filepath.Join(keys, "pub.b64")
	otherKey := filepath.Join(keys, "other.b64")
	privKey := filepath.Join(keys, "priv.pem")
	for p, b := range map[string][]byte{
		pemKey:   pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}),
		rawKey:   []byte(base64.StdEncoding.EncodeToString(pub) + "\n"),
		otherKey: []byte(base64.StdEncoding.EncodeToString(other)),
		privKey:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")}),
	} {
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	signed := signedProof(t, priv)
	forged := signedProof(t, priv)
	// Rewrite the manifest with a fresh, matching digest: only the
	// signature can tell.
	png := []byte("another picture")
	sum := sha256.Sum256(png)
	_ = os.WriteFile(filepath.Join(forged, "home.png"), png, 0o600)
	_ = os.WriteFile(filepath.Join(forged, "manifest.json"), []byte(`{"signed":"manifest.sig.json","digests":{"home.png":"sha256:`+hex.EncodeToString(sum[:])+`"}}`), 0o600)
	unsigned := signedProof(t, priv)
	_ = os.Remove(filepath.Join(unsigned, verify.SignatureFile))
	_ = os.WriteFile(filepath.Join(unsigned, "manifest.json"), []byte(`{"digests":{"home.png":"sha256:`+func() string { s := sha256.Sum256([]byte("not really a png")); return hex.EncodeToString(s[:]) }()+`"}}`), 0o600)

	for name, tc := range map[string]struct {
		args []string
		code int
		out  string
	}{
		"signed, PEM key":    {[]string{signed, "--public-key", pemKey}, 0, "signature matches"},
		"signed, base64 key": {[]string{signed, "--public-key", rawKey}, 0, "signature matches"},
		"signed, no key":     {[]string{signed}, 0, "not checked"},
		"signed, other key":  {[]string{signed, "--public-key", otherKey}, verifyFailed, "does not match"},
		"forged, no key":     {[]string{forged}, 0, "not checked"},
		"forged, key":        {[]string{forged, "--public-key", pemKey}, verifyFailed, "does not match"},
		"unsigned, key":      {[]string{unsigned, "--public-key", pemKey}, verifyFailed, "not signed"},
		"unsigned, no key":   {[]string{unsigned}, 0, "not signed"},
		"not a public key":   {[]string{signed, "--public-key", privKey}, verifyUsageOK, "PUBLIC KEY"},
		"missing key file":   {[]string{signed, "--public-key", filepath.Join(keys, "nope")}, verifyUsageOK, "--public-key"},
	} {
		t.Run(name, func(t *testing.T) {
			code, msg := verifyExit(t, append([]string{"check-proof"}, tc.args...)...)
			if code != tc.code || !strings.Contains(msg, tc.out) {
				t.Fatalf("exit %d, want %d with %q: %s", code, tc.code, tc.out, msg)
			}
		})
	}
}
