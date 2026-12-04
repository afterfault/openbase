// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// The record column (jsonb) gives an x402 requirement back with its own
// key order and spacing: the agent's later reports of the same action
// must still match it, and a changed requirement or amount must not.
func TestSameRequestX402(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	rec := func(amount, req string) contract.Action {
		return contract.Action{Method: "GET", URL: "https://api.example/paid", CreatedAt: at, Transaction: &contract.ActionTransaction{Kind: "x402", Source: "x402",
			Origin: "https://api.example", Amount: amount, Currency: "USDC", X402: &contract.X402Payment{Version: 2, Requirement: json.RawMessage(req)}}}
	}
	sent := rec("0.010000", `{"scheme":"exact","network":"eip155:84532","amount":"10000","maxTimeoutSeconds":60,"extra":{"name":"USDC","version":"2"}}`)
	stored := rec("0.010000", `{"extra": {"name": "USDC", "version": "2"}, "amount": "10000", "scheme": "exact", "network": "eip155:84532", "maxTimeoutSeconds": 60}`)
	if !sameRequest(stored, sent) {
		t.Fatal("the stored form of the same requirement did not match")
	}
	for name, other := range map[string]contract.Action{
		"amount":      rec("0.020000", `{"scheme":"exact","network":"eip155:84532","amount":"10000","maxTimeoutSeconds":60,"extra":{"name":"USDC","version":"2"}}`),
		"requirement": rec("0.010000", `{"scheme":"exact","network":"eip155:84532","amount":"20000","maxTimeoutSeconds":60,"extra":{"name":"USDC","version":"2"}}`),
		"number":      rec("0.010000", `{"scheme":"exact","network":"eip155:84532","amount":"10000","maxTimeoutSeconds":60.0,"extra":{"name":"USDC","version":"2"}}`),
	} {
		if sameRequest(stored, other) {
			t.Errorf("%s changed, still the same request", name)
		}
	}
}
