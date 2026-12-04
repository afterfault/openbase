// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/receipt"
	"github.com/afterfault/openbase/internal/safeaction"
	"github.com/afterfault/openbase/internal/store"
)

// An agent's report of a payment is checked as strictly as the mandate
// that will be held to it: the request's own origin, a canonical amount,
// a known kind and source, and x402 details only on an x402 payment.
func TestCheckTransaction(t *testing.T) {
	x402 := &contract.X402Payment{Version: 2, Scheme: "exact", Network: "eip155:84532", Asset: "0x036CbD53842c5426634e7929541eC2318f3dCF7e",
		PayTo: "0x209693Bc6afc0C5328bA36FaF03C514EF312287C", Atomic: "10000", Requirement: json.RawMessage(`{"scheme":"exact"}`)}
	ok := func() contract.Action {
		return contract.Action{URL: "https://airline.example/api/checkout", Transaction: &contract.ActionTransaction{Kind: receipt.KindCheckout,
			Source: safeaction.SourceCheckoutJSON, Origin: "https://airline.example", Amount: "42.50", Currency: "USD"}}
	}
	if err := checkTransaction(ok()); err != nil {
		t.Fatal(err)
	}
	pay := ok()
	pay.URL, pay.Transaction = "https://api.example/paid", &contract.ActionTransaction{Kind: receipt.KindX402, Source: safeaction.SourceX402,
		Origin: "https://api.example", Amount: "0.010000", Currency: "USDC", X402: x402}
	if err := checkTransaction(pay); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(x *contract.Action){
		"lookalike origin":  func(x *contract.Action) { x.URL = "https://airline.example.evil.test/api/checkout" },
		"other origin":      func(x *contract.Action) { x.Transaction.Origin = "https://www.airline.example" },
		"not canonical":     func(x *contract.Action) { x.Transaction.Amount = "42.5" },
		"zero":              func(x *contract.Action) { x.Transaction.Amount = "0.00" },
		"unknown currency":  func(x *contract.Action) { x.Transaction.Currency, x.Transaction.Amount = "XYZ", "42.50" },
		"currency exponent": func(x *contract.Action) { x.Transaction.Currency = "JPY" },
		"unknown kind":      func(x *contract.Action) { x.Transaction.Kind = "wire" },
		"text source":       func(x *contract.Action) { x.Transaction.Source = "page-text" },
		"x402 on checkout":  func(x *contract.Action) { x.Transaction.X402 = x402 },
		"x402 without details": func(x *contract.Action) {
			x.Transaction.Kind, x.Transaction.Source = receipt.KindX402, safeaction.SourceX402
		},
	} {
		x := ok()
		change(&x)
		if err := checkTransaction(x); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, change := range map[string]func(p *contract.X402Payment){
		"version":     func(p *contract.X402Payment) { p.Version = 3 },
		"huge":        func(p *contract.X402Payment) { p.Requirement = json.RawMessage(`"` + strings.Repeat("a", 9<<10) + `"`) },
		"not json":    func(p *contract.X402Payment) { p.Requirement = json.RawMessage("{") },
		"long fields": func(p *contract.X402Payment) { p.PayTo = strings.Repeat("0", 200) },
	} {
		x, p := pay, *x402
		t2 := *pay.Transaction
		change(&p)
		t2.X402, x.Transaction = &p, &t2
		if err := checkTransaction(x); err == nil {
			t.Errorf("x402 %s: accepted", name)
		}
	}
}

// The payer gets the mandate, the resource and the requirement, with the
// operator's bearer token, and must answer a single header value.
func TestX402Payment(t *testing.T) {
	answer := `{"payment":"eyJ4NDAyVmVyc2lvbiI6Mn0"}`
	var got map[string]any
	payer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = io.WriteString(w, answer)
	}))
	defer payer.Close()
	a := &API{cfg: config.Config{X402PayerURL: payer.URL, X402PayerToken: "tok"}}
	x := contract.Action{URL: "https://api.example/paid", Transaction: &contract.ActionTransaction{Kind: receipt.KindX402,
		X402: &contract.X402Payment{Version: 2, Requirement: json.RawMessage(`{"scheme":"exact"}`)}}}
	p, err := a.x402Payment(t.Context(), "mdt_0123456789abcdef0123456789abcdef", x)
	if err != nil || p != "eyJ4NDAyVmVyc2lvbiI6Mn0" {
		t.Fatalf("payment %q, %v", p, err)
	}
	if got["mandateId"] != "mdt_0123456789abcdef0123456789abcdef" || got["resource"] != x.URL || got["x402Version"] != float64(2) {
		t.Fatalf("payer got %v", got)
	}
	for _, bad := range []string{`{"payment":""}`, `{"payment":"a\r\nX-Evil: 1"}`, `{"payment":"` + strings.Repeat("a", 13<<10) + `"}`, `not json`} {
		answer = bad
		if _, err := a.x402Payment(t.Context(), "mdt_0123456789abcdef0123456789abcdef", x); err == nil {
			t.Errorf("payer answer %.40q accepted", bad)
		}
	}
	a.cfg.X402PayerToken = "wrong"
	answer = `{"payment":"x"}`
	if _, err := a.x402Payment(t.Context(), "mdt_0123456789abcdef0123456789abcdef", x); err == nil {
		t.Error("a 401 from the payer was taken as a payment")
	}
}

func TestMandateStatus(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	m := store.Mandate{Currency: "USD", MaxMinor: 20000, PerMinor: 15000, MaxCount: 3, NotBefore: at.Add(-time.Hour), NotAfter: at.Add(time.Hour)}
	revoked := at
	for want, change := range map[string]func(m *store.Mandate){
		"active":  func(*store.Mandate) {},
		"pending": func(m *store.Mandate) { m.NotBefore = at.Add(time.Minute) },
		"expired": func(m *store.Mandate) { m.NotAfter = at },
		"spent":   func(m *store.Mandate) { m.Uses = 3 },
		"revoked": func(m *store.Mandate) { m.RevokedAt = &revoked },
	} {
		c := m
		change(&c)
		if v := viewMandate(c, at); v.Status != want || v.Remaining != "200.00" {
			t.Errorf("%s: %+v", want, v)
		}
	}
}
