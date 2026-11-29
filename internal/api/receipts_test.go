// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"crypto/ed25519"
	"encoding/json"
	"testing"

	"github.com/afterfault/openbase/internal/botauth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/receipt"
)

// The receipt key ID must be the Web Bot Auth key ID, so a receipt
// verifies against the project's key directory.
func TestReceiptKeyIsTheBotAuthKey(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i * 7)
	}
	pub := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	if receipt.Thumbprint(pub) != botauth.Thumbprint(pub) {
		t.Fatalf("thumbprints differ: %s, %s", receipt.Thumbprint(pub), botauth.Thumbprint(pub))
	}
	dir, err := json.Marshal(map[string]any{"keys": []botauth.JWK{botauth.PublicJWK(pub)}})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := receipt.ParseKeys(dir)
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := keys[botauth.Thumbprint(pub)]; !ok || !k.Public.Equal(pub) {
		t.Fatalf("directory keys %+v", keys)
	}
	for agent, want := range map[string]string{
		"https://agent.example":     "https://agent.example/.well-known/http-message-signatures-directory",
		"https://agent.example/":    "https://agent.example/.well-known/http-message-signatures-directory",
		"https://agent.example/dir": "https://agent.example/dir",
	} {
		if got, err := receipt.DirectoryURL(agent); err != nil || got != want {
			t.Errorf("%s: %s %v, want %s", agent, got, err, want)
		}
	}
}

func TestShownDigestCoversTheRequest(t *testing.T) {
	x := contract.Action{ID: "act_0123456789ab", Method: "POST", URL: "https://shop.test/checkout", Host: "shop.test", Summary: "POST shop.test/checkout", RequestDigest: "sha256:00"}
	a, err := receipt.DigestOf(shownOf(x))
	if err != nil {
		t.Fatal(err)
	}
	x.URL += "?qty=9"
	b, err := receipt.DigestOf(shownOf(x))
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("the shown digest ignores the URL")
	}
}
