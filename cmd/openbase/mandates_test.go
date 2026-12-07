// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/receipt"
)

// The mandate key stays a local file, 0600, never overwritten; a mandate
// signed offline decodes and verifies with that key.
func TestMandatesKeygenAndSign(t *testing.T) {
	t.Setenv("OPENBASE_HOME", t.TempDir())
	key := filepath.Join(t.TempDir(), "k.json")
	out := &bytes.Buffer{}
	if err := mandatesCommand(t.Context(), []string{"keygen", "--key", key}, out); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(key); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o600) {
		t.Fatalf("key file %v %v", st, err)
	}
	if err := mandatesCommand(t.Context(), []string{"keygen", "--key", key}, &bytes.Buffer{}); err == nil {
		t.Fatal("keygen overwrote a key")
	}
	priv, err := readMandateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "m.json")
	args := []string{"create", "--key", key, "--project", "6a0d7c6e-5a4f-4c39-9b8e-0f1e2d3c4b5a", "--origin", "https://airline.example",
		"--currency", "usd", "--max", "200.00", "--per", "150.00", "--count", "3", "--valid", "2h", "--no-register", "--out", file}
	if err := mandatesCommand(t.Context(), args, out); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	e, err := receipt.DecodeMandate(data)
	if err != nil {
		t.Fatal(err)
	}
	m := e.Mandate
	if e.Signature.KeyID != receipt.Thumbprint(priv.Public().(ed25519.PublicKey)) || m.Scope.Currency != "USD" || m.Scope.MaxCount != 3 ||
		m.Scope.Actions[0] != receipt.KindCheckout || m.Scope.Origins[0] != "https://airline.example" {
		t.Fatalf("mandate %+v", e)
	}
	from, _ := receipt.ParseTime(m.NotBefore)
	until, _ := receipt.ParseTime(m.NotAfter)
	if until.Sub(from).Hours() != 2 {
		t.Fatalf("window %s to %s", m.NotBefore, m.NotAfter)
	}
	// What a mandate must have is refused before anything is signed.
	for name, change := range map[string][]string{
		"no end":           {"--valid", "0s"},
		"over the total":   {"--per", "250.00"},
		"bad amount":       {"--max", "200.001"},
		"lookalike scope":  {"--origin", "https://*.com"},
		"origin with path": {"--origin", "https://airline.example/pay"},
		"unknown kind":     {"--actions", "wire"},
		"no out":           {"--out", ""},
	} {
		a := append([]string{}, args...)
		for i := 0; i < len(change); i += 2 {
			replaced := false
			for j := range a {
				if a[j] == change[i] {
					a[j+1], replaced = change[i+1], true
					break
				}
			}
			if !replaced {
				a = append(a, change[i], change[i+1])
			}
		}
		if err := mandatesCommand(t.Context(), a, &bytes.Buffer{}); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
}

// receipts verify shows a mandate receipt's mandate, charge and payment,
// and --mandate-key requires the person's own key.
func TestReceiptsVerifyMandate(t *testing.T) {
	vector := filepath.Join("..", "..", "internal", "receipt", "testdata")
	file, key := filepath.Join(vector, "mandate-receipt.json"), filepath.Join(vector, "vector-key.json")
	out := &bytes.Buffer{}
	if err := receiptsCommand(t.Context(), []string{"verify", file, "--key", key}, out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"mandate     mdt_0123456789abcdef0123456789abcdef", "not checked", "within the mandate", "payment 2 of 3"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	// The test person's key (internal/receipt's userKey) as a public JWK
	// and as the private key file the CLI writes; and someone else's.
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(0x20 + i)
	}
	user := ed25519.NewKeyFromSeed(seed)
	dir := t.TempDir()
	write := func(name string, v any) string {
		b, _ := json.Marshal(v)
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	b64 := base64.RawURLEncoding.EncodeToString
	public := write("pub.json", receipt.JWK{Kty: "OKP", Crv: "Ed25519", X: b64(user.Public().(ed25519.PublicKey))})
	private := write("priv.json", mandateKeyFile{Kty: "OKP", Crv: "Ed25519", X: b64(user.Public().(ed25519.PublicKey)), D: b64(seed)})
	other := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	stranger := write("other.json", receipt.JWK{Kty: "OKP", Crv: "Ed25519", X: b64(other.Public().(ed25519.PublicKey))})
	for _, k := range []string{public, private} {
		out.Reset()
		if err := receiptsCommand(t.Context(), []string{"verify", file, "--key", key, "--mandate-key", k}, out); err != nil || !strings.Contains(out.String(), "(your key)") {
			t.Errorf("--mandate-key %s: %v\n%s", k, err, out)
		}
	}
	if err := receiptsCommand(t.Context(), []string{"verify", file, "--key", key, "--mandate-key", stranger}, &bytes.Buffer{}); err == nil {
		t.Error("a mandate signed by another key passed --mandate-key")
	}
	plain := filepath.Join(vector, "vector-receipt.json")
	if err := receiptsCommand(t.Context(), []string{"verify", plain, "--key", key, "--mandate-key", public}, &bytes.Buffer{}); err == nil {
		t.Error("a receipt with no mandate passed --mandate-key")
	}
}
