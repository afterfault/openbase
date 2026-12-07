// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/afterfault/openbase/internal/receipt"
)

// TestMandates is a mandate end to end (docs/mandates.md) in a real
// browser: the CLI makes the person's key, registers its public half and
// signs two mandates; a session that names them has a checkout read from
// its JSON approved within budget, with a receipt that verifies offline
// against both keys, while a payment over what is left stays held; and an
// x402 resource on Base Sepolia test USDC is paid through a mock payer, the
// page getting the resource and the receipt the settlement. No real money
// moves: the payer is this test's own server.
func TestMandates(t *testing.T) {
	var mu sync.Mutex
	var asked []map[string]any
	payer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer payer-test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var v map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &v)
		mu.Lock()
		asked = append(asked, v)
		mu.Unlock()
		_, _ = io.WriteString(w, `{"payment":"bW9jay1wYXltZW50"}`)
	}))
	defer payer.Close()
	t.Setenv("OPENBASE_X402_PAYER_URL", payer.URL)
	t.Setenv("OPENBASE_X402_PAYER_TOKEN", "payer-test-token")
	f, shop, _ := safeStack(t)
	ctx := t.Context()
	t.Setenv("OPENBASE_URL", f.base)
	t.Setenv("OPENBASE_API_KEY", f.key)
	t.Setenv("OPENBASE_HOME", t.TempDir())
	key := f.key

	f.json(ctx, "PUT", "/v1/x/botauth/settings", key, `{"signatureAgent":"https://agent.example/","scope":["mandates.test"]}`).expect(t, 200, nil)
	f.json(ctx, "POST", "/v1/x/botauth/keys", key, `{}`).expect(t, 201, nil)
	dir := filepath.Join(t.TempDir(), "directory.json")
	r := f.json(ctx, "GET", "/v1/x/botauth/directories/"+f.project, "", "")
	r.expect(t, 200, nil)
	if err := os.WriteFile(dir, r.data, 0o600); err != nil {
		t.Fatal(err)
	}

	cliOut(t, "mandates", "keygen")
	userKey, err := defaultMandateKey()
	if err != nil {
		t.Fatal(err)
	}
	cliOut(t, "mandates", "signers", "add", "--label", "test person")
	create := func(args ...string) string {
		var v struct{ ID, Status string }
		if err := json.Unmarshal([]byte(cliOut(t, append([]string{"mandates", "create", "--origin", shop.base, "--valid", "1h", "--json"}, args...)...)), &v); err != nil || v.Status != "active" {
			t.Fatalf("create %v: %+v %v", args, v, err)
		}
		return v.ID
	}
	usd := create("--currency", "USD", "--max", "50.00", "--per", "40.00", "--count", "2")
	usdc := create("--currency", "USDC", "--max", "0.050000", "--per", "0.020000", "--count", "3", "--actions", "x402")
	if out := cliOut(t, "mandates", "list"); !strings.Contains(out, usd) || !strings.Contains(out, usdc) {
		t.Fatalf("list: %s", out)
	}

	settings := func(ids ...string) string {
		return obj(t, map[string]any{"keepAlive": true, "browserSettings": map[string]any{"safeActions": map[string]any{"mode": "hold", "mandates": ids}}})
	}
	f.json(ctx, "POST", "/v1/sessions", key, settings("mdt_00000000000000000000000000000000")).expect(t, 400, nil)
	f.json(ctx, "POST", "/v1/sessions", f.otherKey, settings(usd)).expect(t, 400, nil)
	b := f.create(t, key, settings(usd, usdc))
	defer f.release(t, key, b.ID)
	safeAgentLog(t, f, b.ID)
	c := dial(t, b.ConnectURL)
	defer func() { _ = c.CloseNow() }()
	seq := 0
	p := safeOpen(t, c, &seq, shop.base+"/login?as=alice&next=/cart")
	p.title("Cart")
	receipts := func() []receipt.Envelope {
		var v struct{ Receipts []receipt.Envelope }
		f.json(ctx, "GET", "/v1/x/sessions/"+b.ID+"/receipts", key, "").expect(t, 200, &v)
		return v.Receipts
	}
	checkout := func(total string) {
		p.run("window.out = 'waiting'; fetch('/api/checkout', {method: 'POST', headers: {'content-type': 'application/json'}, body: JSON.stringify({item: 'kettle', total: '" +
			total + "', currency: 'USD'})}).then((r) => r.json()).then((j) => window.out = 'ok ' + j.orderId, (e) => window.out = 'err ' + e.name)")
	}

	t.Run("a checkout within the mandate is approved, with a receipt", func(t *testing.T) {
		checkout("39.00")
		p.wait("window.out", "ok ORD-")
		safeEventually(t, "the receipt", func() bool { return len(receipts()) == 1 })
		e := receipts()[0]
		rc := e.Receipt
		if rc.Version != receipt.VersionMandate || rc.Confirmation.By != "mandate:"+usd || rc.Transaction == nil || rc.Transaction.Amount != "39.00" ||
			rc.Transaction.Currency != "USD" || rc.Transaction.MerchantOrigin != shop.base || !strings.HasPrefix(rc.Transaction.OrderID, "ORD-") ||
			rc.Charge == nil || rc.Charge.SpentAfter != "39.00" || rc.Charge.Use != 1 {
			t.Fatalf("receipt %+v %+v %+v", rc, rc.Transaction, rc.Charge)
		}
		raw, _ := json.Marshal(e)
		file := filepath.Join(t.TempDir(), "receipt.json")
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		out := cliOut(t, "receipts", "verify", file, "--key", dir, "--mandate-key", userKey)
		if !strings.Contains(out, "(your key)") || !strings.Contains(out, "39.00 USD") {
			t.Fatalf("verify: %s", out)
		}
		var m struct {
			Spent, Remaining string
			Uses             int
		}
		f.json(ctx, "GET", "/v1/x/mandates/"+usd, key, "").expect(t, 200, &m)
		if m.Spent != "39.00" || m.Remaining != "11.00" {
			t.Fatalf("mandate after one payment %+v", m)
		}
		n := 0
		for _, o := range shop.state(t).Orders {
			if o.Item == "json 39.00" {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("the shop took %d orders for the approved checkout", n)
		}
		t.Logf("checkout of 39.00 USD: approved by %s, shop orders %d, mandate spent %s of 50.00 (uses %d)\n$ openbase receipts verify receipt.json --key directory.json --mandate-key <person's key>\n%s", rc.Confirmation.By, n, m.Spent, m.Uses, out)
	})

	t.Run("over what is left, the payment stays held for a person", func(t *testing.T) {
		checkout("12.00")
		a := f.heldFor(t, key, b.ID, "/api/checkout")
		if a.Transaction == nil || a.Transaction.Amount != "12.00" {
			t.Fatalf("held %+v", a.Transaction)
		}
		f.decideAction(t, key, b.ID, a.ID, "reject", "", 200)
		p.wait("window.out", "err TypeError")
		var m struct{ Spent string }
		f.json(ctx, "GET", "/v1/x/mandates/"+usd, key, "").expect(t, 200, &m)
		if m.Spent != "39.00" {
			t.Fatalf("spent %s after a held payment", m.Spent)
		}
		t.Logf("checkout of 12.00 USD (11.00 left): held for a person as %s, transaction %s %s; rejected; mandate spent still %s", a.ID, a.Transaction.Amount, a.Transaction.Currency, m.Spent)
	})

	t.Run("an x402 payment is made by the payer within its mandate", func(t *testing.T) {
		p.run("window.out = 'waiting'; fetch('/paid').then((r) => r.status === 200 ? r.json().then((j) => window.out = 'ok ' + j.report) : (window.out = 'status ' + r.status), (e) => window.out = 'err ' + e.name)")
		p.wait("window.out", "ok sunny")
		if got := shop.state(t).Payments; len(got) != 1 || got[0] != "bW9jay1wYXltZW50" {
			t.Fatalf("the resource got payments %q", got)
		}
		mu.Lock()
		n := len(asked)
		first := map[string]any{}
		if n > 0 {
			first = asked[0]
		}
		mu.Unlock()
		if n != 1 || first["mandateId"] != usdc || first["resource"] != shop.base+"/paid" {
			t.Fatalf("payer asked %d times: %v", n, first)
		}
		safeEventually(t, "the x402 receipt", func() bool { return len(receipts()) == 2 })
		rc := receipts()[1].Receipt
		if rc.Transaction == nil || rc.Transaction.Kind != receipt.KindX402 || rc.Transaction.Amount != "0.010000" || rc.Transaction.Currency != "USDC" ||
			rc.Transaction.Settlement == nil || rc.Transaction.Settlement.Network != "eip155:84532" {
			t.Fatalf("x402 receipt %+v", rc.Transaction)
		}
		raw, _ := json.Marshal(receipts()[1])
		file := filepath.Join(t.TempDir(), "x402.json")
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		out := cliOut(t, "receipts", "verify", file, "--key", dir, "--mandate-key", userKey)
		if !strings.Contains(out, "settlement  0xabab") {
			t.Fatalf("verify: %s", out)
		}
		t.Logf("x402 GET /paid: payer asked %d time(s), resource got %d payment(s), page got the resource\n$ openbase receipts verify x402.json --key directory.json --mandate-key <person's key>\n%s", n, len(shop.state(t).Payments), out)
	})

	t.Run("a revoked mandate approves nothing, and a person cannot pay x402", func(t *testing.T) {
		cliOut(t, "mandates", "revoke", usd)
		checkout("5.00")
		a := f.heldFor(t, key, b.ID, "/api/checkout")
		f.decideAction(t, key, b.ID, a.ID, "reject", "", 200)
		p.wait("window.out", "err TypeError")
		cliOut(t, "mandates", "revoke", usdc)
		p.run("window.out = 'waiting'; fetch('/paid').then((r) => window.out = 'status ' + r.status, (e) => window.out = 'err ' + e.name)")
		a = f.heldFor(t, key, b.ID, "/paid")
		if a.Transaction == nil || a.Transaction.Kind != receipt.KindX402 {
			t.Fatalf("held x402 %+v", a.Transaction)
		}
		f.decideAction(t, key, b.ID, a.ID, "approve", "", 409)
		f.decideAction(t, key, b.ID, a.ID, "reject", "", 200)
		p.wait("window.out", "status 402")
		if got := shop.state(t).Payments; len(got) != 1 {
			t.Fatalf("payments %q", got)
		}
		// One action for the one request: the rejected 402 is not held
		// again on its way to the page.
		n := 0
		for _, x := range f.safeActions(t, key, b.ID, "") {
			if strings.Contains(x.URL, "/paid") {
				n++
			}
		}
		if n != 2 {
			t.Fatalf("%d actions for /paid, want 2 (one paid, one rejected)", n)
		}
	})
}
