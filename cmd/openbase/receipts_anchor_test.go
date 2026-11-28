// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// From the PR #42 review: anyone can mint a receipt that names their own
// key directory, so verify needs a key the caller trusts.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/receipt"
)

func TestReview42SelfCertifiedReceiptVerifies(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader) // the forger's own key
	pub := priv.Public().(ed25519.PublicKey)
	dir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "OKP", "crv": "Ed25519", "x": base64.RawURLEncoding.EncodeToString(pub)}}})
	}))
	defer dir.Close()
	agent := dir.URL + "/.well-known/http-message-signatures-directory" // in real life: https://receipts.anything.example
	sid, act := "4f1c2a9e-1b7d-4c6e-9a51-2d3f8e0b7c11", "act_0123456789ab"
	choice, err := receipt.SealChoice(priv, receipt.ChoiceRecord{Session: sid, ActionID: act, SealedAt: "2026-12-01T10:00:02.000Z",
		Source: receipt.SourceAgent, Product: "Electric kettle", Store: "https://shop.example", Agent: receipt.Agent{SignatureAgent: agent}})
	if err != nil {
		t.Fatal(err)
	}
	d := receipt.Digest([]byte("x"))
	e, err := receipt.Sign(priv, receipt.Receipt{ID: "rcp_00112233445566778899aabbccddeeff", IssuedAt: "2026-12-01T10:00:06.250Z",
		Agent: receipt.Agent{SignatureAgent: agent}, Session: sid, ActionID: act,
		Confirmation: receipt.Confirmation{By: "live-view", At: "2026-12-01T10:00:05.000Z", Shown: receipt.Shown{Summary: "POST shop.example/checkout", Digest: d}},
		Action:       receipt.Action{Method: "POST", Origin: "https://shop.example", RequestDigest: d, HeldAt: "2026-12-01T10:00:01.500Z"},
		Result:       receipt.Result{Status: 200, CompletedAt: "2026-12-01T10:00:06.000Z", OrderID: "1001", OrderIDSource: receipt.OrderFromText},
		Choice:       choice, Proof: receipt.Proof{After: d}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(e)
	path := filepath.Join(t.TempDir(), "forged.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	// --allow-http only because httptest serves http; an https host behaves the same.
	err = verifyReceipt(t.Context(), &out, path, verifyAnchor{}, true, false)
	if err == nil || strings.HasPrefix(out.String(), "Valid receipt") || !strings.Contains(err.Error(), "--expect-agent") {
		t.Fatalf("a receipt verified with no key to trust: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := verifyReceipt(t.Context(), &out, path, verifyAnchor{}, true, true); err == nil || !strings.Contains(out.String(), `"valid": false`) || !strings.Contains(out.String(), "reason") {
		t.Fatalf("--json with no anchor: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := verifyReceipt(t.Context(), &out, path, verifyAnchor{agent: "https://openbase.example/v1/x/botauth/directories/p"}, true, false); err == nil || !strings.Contains(err.Error(), "names Signature-Agent") {
		t.Fatalf("a receipt naming another Signature-Agent passed --expect-agent: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := verifyReceipt(t.Context(), &out, path, verifyAnchor{agent: agent}, true, false); err != nil || !strings.HasPrefix(out.String(), "Valid receipt") {
		t.Fatalf("--expect-agent naming the receipt's own agent: %v\n%s", err, out.String())
	}
}
