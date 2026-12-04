// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package receipt

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// userKey is the test person's mandate key: the bytes 0x20 to 0x3f.
func userKey() ed25519.PrivateKey {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(0x20 + i)
	}
	return ed25519.NewKeyFromSeed(seed)
}

func testMandate() Mandate {
	return Mandate{ID: "mdt_0123456789abcdef0123456789abcdef", Project: "6a0d7c6e-5a4f-4c39-9b8e-0f1e2d3c4b5a",
		IssuedAt: "2026-12-01T09:00:00.000Z", NotBefore: "2026-12-01T09:00:00.000Z", NotAfter: "2026-12-01T11:00:00.000Z",
		Scope: MandateScope{Origins: []string{"https://airline.example", "https://*.airline.example"}, Actions: []string{KindCheckout},
			Currency: "USD", MaxAmount: "200.00", PerTransaction: "150.00", MaxCount: 3},
		Description: "Flights up to $200 on airline.example"}
}

func signedMandate(t *testing.T, m Mandate) MandateEnvelope {
	t.Helper()
	e, err := SignMandate(userKey(), m)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestAmounts(t *testing.T) {
	for _, c := range []struct {
		in, cur string
		minor   int64
		out     string
	}{
		{"12.5", "USD", 1250, "12.50"}, {"12.50", "USD", 1250, "12.50"}, {"12.500", "USD", 1250, "12.50"},
		{"0.01", "USD", 1, "0.01"}, {"0", "USD", 0, "0.00"}, {"1000", "JPY", 1000, "1000"},
		{"0.010000", "USDC", 10000, "0.010000"}, {"0.01", "USDC", 10000, "0.010000"}, {"1.234", "KWD", 1234, "1.234"},
	} {
		n, err := ParseAmount(c.in, c.cur)
		if err != nil || n != c.minor || FormatAmount(n, c.cur) != c.out {
			t.Errorf("ParseAmount(%q, %s) = %d, %v, formats %q; want %d, %q", c.in, c.cur, n, err, FormatAmount(n, c.cur), c.minor, c.out)
		}
	}
	for _, c := range []struct{ in, cur string }{
		{"12.345", "USD"}, {"1.5", "JPY"}, {"-1", "USD"}, {"1e3", "USD"}, {"01", "USD"}, {".5", "USD"}, {"5.", "USD"},
		{"1,000", "USD"}, {" 1", "USD"}, {"1", "usd"}, {"1", "XYZ"}, {"1", "US"}, {"0x10", "USD"}, {"99999999999999999999", "USD"},
		{"1.0000001", "USDC"}, {"NaN", "USD"}, {"Infinity", "USD"},
	} {
		if n, err := ParseAmount(c.in, c.cur); err == nil {
			t.Errorf("ParseAmount(%q, %s) = %d, want an error", c.in, c.cur, n)
		}
	}
	for _, c := range []struct{ in, cur string }{{"1.5", "USD"}, {"-5", "USD"}, {"05", "USD"}, {"1e2", "USD"}, {"5", "BTC"}} {
		if n, err := MinorAmount(c.in, c.cur); err == nil {
			t.Errorf("MinorAmount(%q, %s) = %d, want an error", c.in, c.cur, n)
		}
	}
	// Round trip, randomized: formatting then parsing gives back the
	// minor units for every currency exponent.
	r := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		cur := []string{"USD", "JPY", "KWD", "USDC"}[r.IntN(4)]
		n := r.Int64N(maxMinor + 1)
		if r.IntN(3) == 0 {
			n = r.Int64N(1000)
		}
		got, err := ParseAmount(FormatAmount(n, cur), cur)
		if err != nil || got != n {
			t.Fatalf("round trip of %d %s through %q gave %d, %v", n, cur, FormatAmount(n, cur), got, err)
		}
	}
}

func TestOriginScope(t *testing.T) {
	s := MandateScope{Origins: []string{"https://airline.example", "https://*.pay.example", "http://localhost:8080"}}
	in := []string{"https://airline.example", "https://www.pay.example", "https://a.b.pay.example", "http://localhost:8080"}
	out := []string{
		"https://airline.example.evil.test", // lookalike suffix
		"https://evilairline.example",       // lookalike prefix
		"https://www.airline.example",       // a bare origin is that host only
		"http://airline.example",            // another scheme
		"https://airline.example:8443",      // another port
		"https://pay.example",               // a wildcard is the hosts under it, not the host
		"https://xn--irline-bva.example",    // a punycode homograph is another host
		"https://evilpay.example",
		"https://www.pay.example.evil.test",
		"http://localhost", "http://localhost:8081", "https://localhost:8080",
		"", "https://", "https://*.pay.example", "https://AIRLINE.example",
	}
	for _, o := range in {
		if !s.InScope(o) {
			t.Errorf("%q is not in scope, want it in", o)
		}
	}
	for _, o := range out {
		if s.InScope(o) {
			t.Errorf("%q is in scope, want it out", o)
		}
	}
	// OriginOf canonicalizes what the browser sends.
	for raw, want := range map[string]string{
		"https://Airline.Example./book?x=1": "https://airline.example",
		"https://airline.example:443/":      "https://airline.example",
		"http://localhost:8080/pay":         "http://localhost:8080",
		"https://user@airline.example/":     "",
		"ftp://airline.example/":            "",
		"https://[::1]:8443/x":              "https://[::1]:8443",
	} {
		if got := OriginOf(raw); got != want {
			t.Errorf("OriginOf(%q) = %q, want %q", raw, got, want)
		}
	}
	for _, bad := range []string{"https://*.com", "https://Airline.example", "https://airline.example/", "https://airline.example:443",
		"https://a..b", "airline.example", "https://*.[::1]", "https://-a.example", "https://air line.example", "https://airline.example:0"} {
		if _, err := parseOrigin(bad); err == nil {
			t.Errorf("parseOrigin(%q) accepted it", bad)
		}
	}
}

func TestMandateSignAndDecode(t *testing.T) {
	e := signedMandate(t, testMandate())
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeMandate(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.Mandate.User.X == "" || got.Signature.KeyID != Thumbprint(userKey().Public().(ed25519.PublicKey)) {
		t.Fatalf("decoded %+v", got)
	}
	// Any change to the signed body breaks the signature.
	for _, tamper := range []func(m *Mandate){
		func(m *Mandate) { m.Scope.MaxAmount = "2000.00" },
		func(m *Mandate) { m.Scope.Origins = append(m.Scope.Origins, "https://evil.example") },
		func(m *Mandate) { m.NotAfter = "2026-12-02T11:00:00.000Z" },
		func(m *Mandate) {
			m.Scope.Currency, m.Scope.MaxAmount, m.Scope.PerTransaction = "USDC", "200.000000", "150.000000"
		},
		func(m *Mandate) { m.Scope.MaxCount = 30 },
	} {
		x := e
		x.Mandate.Scope.Origins = append([]string(nil), e.Mandate.Scope.Origins...)
		tamper(&x.Mandate)
		if err := VerifyMandate(x); !errors.Is(err, ErrInvalid) {
			t.Errorf("a tampered mandate verified: %v", err)
		}
	}
	// Another key re-signing it is not the mandate's user.
	other := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, 32))
	x := e
	x.Signature, _ = sign(other, mandateContext, e.Mandate)
	if err := VerifyMandate(x); err == nil {
		t.Error("a mandate signed by another key verified")
	}
	for _, bad := range []string{
		strings.Replace(string(raw), `"mandate":{`, `"mandate":{"extra":1,`, 1),
		strings.Replace(string(raw), `"description":"Flights up to $200 on airline.example"}`, `"description":""}`, 1),
		string(raw) + "x",
	} {
		if _, err := DecodeMandate([]byte(bad)); err == nil {
			t.Errorf("DecodeMandate accepted %s", bad)
		}
	}
	for name, change := range map[string]func(m *Mandate){
		"id":           func(m *Mandate) { m.ID = "mdt_123" },
		"window":       func(m *Mandate) { m.NotAfter = m.NotBefore },
		"long window":  func(m *Mandate) { m.NotAfter = "2028-12-01T11:00:00.000Z" },
		"no origins":   func(m *Mandate) { m.Scope.Origins = nil },
		"psl wildcard": func(m *Mandate) { m.Scope.Origins = []string{"https://*.com"} },
		"action":       func(m *Mandate) { m.Scope.Actions = []string{"refund"} },
		"currency":     func(m *Mandate) { m.Scope.Currency = "usd" },
		"amount form":  func(m *Mandate) { m.Scope.MaxAmount = "200" },
		"per above":    func(m *Mandate) { m.Scope.PerTransaction = "250.00" },
		"zero":         func(m *Mandate) { m.Scope.PerTransaction, m.Scope.MaxAmount = "0.00", "0.00" },
		"count":        func(m *Mandate) { m.Scope.MaxCount = 0 },
		"project":      func(m *Mandate) { m.Project = "" },
	} {
		m := testMandate()
		change(&m)
		if _, err := SignMandate(userKey(), m); err == nil {
			t.Errorf("%s: SignMandate accepted an invalid mandate", name)
		}
	}
}

func TestMandateAllows(t *testing.T) {
	m := signedMandate(t, testMandate()).Mandate
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ok := Bounds{At: at, Kind: KindCheckout, Origin: "https://airline.example", Currency: "USD", Amount: 12000}
	if why := m.Allows(ok); why != "" {
		t.Fatalf("in bounds refused: %s", why)
	}
	for name, b := range map[string]Bounds{
		"expired":         {At: at.Add(time.Hour), Kind: ok.Kind, Origin: ok.Origin, Currency: ok.Currency, Amount: ok.Amount},
		"not yet":         {At: at.Add(-2 * time.Hour), Kind: ok.Kind, Origin: ok.Origin, Currency: ok.Currency, Amount: ok.Amount},
		"lookalike":       {At: at, Kind: ok.Kind, Origin: "https://airline.example.evil.test", Currency: ok.Currency, Amount: ok.Amount},
		"currency":        {At: at, Kind: ok.Kind, Origin: ok.Origin, Currency: "USDC", Amount: ok.Amount},
		"per transaction": {At: at, Kind: ok.Kind, Origin: ok.Origin, Currency: ok.Currency, Amount: 15001},
		"kind":            {At: at, Kind: KindX402, Origin: ok.Origin, Currency: ok.Currency, Amount: ok.Amount},
		"zero":            {At: at, Kind: ok.Kind, Origin: ok.Origin, Currency: ok.Currency},
	} {
		if m.Allows(b) == "" {
			t.Errorf("%s: allowed", name)
		}
	}
}

func mandateReceipt(t *testing.T, change func(r *Receipt)) (Envelope, error) {
	t.Helper()
	priv := vectorKey()
	mandate := signedMandate(t, testMandate())
	session, action := "4f1c2a9e-1b7d-4c6e-9a51-2d3f8e0b7c11", "act_0123456789ab"
	choice, err := SealChoice(priv, ChoiceRecord{Session: session, ActionID: action, SealedAt: "2026-12-01T10:00:02.000Z", Source: SourcePage,
		Store: "https://airline.example", URL: "https://airline.example/checkout", Agent: Agent{SignatureAgent: vectorAgent}})
	if err != nil {
		t.Fatal(err)
	}
	digest := RequestDigest(bytes.Repeat([]byte{7}, SaltBytes), "POST", "https://airline.example/api/orders", []byte(`{"@type":"Order"}`))
	r := Receipt{ID: "rcp_00112233445566778899aabbccddee01", IssuedAt: "2026-12-01T10:00:06.250Z", Agent: Agent{SignatureAgent: vectorAgent},
		Session: session, ActionID: action,
		Confirmation: Confirmation{By: "mandate:" + mandate.Mandate.ID, At: "2026-12-01T10:00:02.000Z", Shown: Shown{Summary: "POST airline.example/api/orders, 120.00 USD", Digest: Digest([]byte("shown"))}},
		Action:       Action{Method: "POST", Origin: "https://airline.example", RequestDigest: digest, HeldAt: "2026-12-01T10:00:01.500Z"},
		Result:       Result{Status: 201, CompletedAt: "2026-12-01T10:00:06.000Z", OrderID: "PNR-4471", OrderIDSource: OrderFromJSON},
		Choice:       choice,
		Proof:        Proof{After: ResponseDigest(201, "", []byte(`{"orderId":"PNR-4471"}`))},
		Mandate:      &mandate,
		Charge:       &Charge{SpentBefore: "30.00", SpentAfter: "150.00", Use: 2},
		Transaction: &Transaction{Kind: KindCheckout, Source: "schema.org", MerchantOrigin: "https://airline.example", Amount: "120.00", Currency: "USD",
			OrderID: "PNR-4471", RequestDigest: digest},
	}
	if change != nil {
		change(&r)
	}
	return Sign(priv, r)
}

func TestMandateReceipt(t *testing.T) {
	e, err := mandateReceipt(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e.Receipt.Version != VersionMandate {
		t.Fatalf("version %q", e.Receipt.Version)
	}
	data := encode(t, e)
	golden(t, "mandate-receipt.json", data)
	v, err := Verify(data, vectorKeys(vectorKey()))
	if err != nil {
		t.Fatal(err)
	}
	if v.MandateBy != Thumbprint(userKey().Public().(ed25519.PublicKey)) {
		t.Fatalf("MandateBy %q", v.MandateBy)
	}
	// A verifier refuses, and an issuer never signs, a payment outside the
	// mandate it names.
	for name, change := range map[string]func(r *Receipt){
		"overspend":        func(r *Receipt) { r.Charge.SpentBefore, r.Charge.SpentAfter = "90.00", "210.00" },
		"spend arithmetic": func(r *Receipt) { r.Charge.SpentAfter = "140.00" },
		"per transaction":  func(r *Receipt) { r.Transaction.Amount, r.Charge.SpentAfter = "160.00", "190.00" },
		"count":            func(r *Receipt) { r.Charge.Use = 4 },
		"expired": func(r *Receipt) {
			r.Confirmation.At, r.Result.CompletedAt, r.IssuedAt = "2026-12-01T11:00:00.000Z", "2026-12-01T11:00:01.000Z", "2026-12-01T11:00:02.000Z"
		},
		"lookalike origin": func(r *Receipt) {
			r.Action.Origin, r.Transaction.MerchantOrigin = "https://airline.example.evil.test", "https://airline.example.evil.test"
		},
		"origin mismatch":   func(r *Receipt) { r.Transaction.MerchantOrigin = "https://www.airline.example" },
		"currency":          func(r *Receipt) { r.Transaction.Currency, r.Transaction.Amount = "USDC", "120.000000" },
		"another mandate":   func(r *Receipt) { r.Confirmation.By = "mandate:mdt_ffffffffffffffffffffffffffffffff" },
		"a person approved": func(r *Receipt) { r.Confirmation.By = "api" },
		"text order id":     func(r *Receipt) { r.Result.OrderIDSource = OrderFromText },
		"order id mismatch": func(r *Receipt) { r.Transaction.OrderID = "PNR-9999" },
		"request digest":    func(r *Receipt) { r.Transaction.RequestDigest = Digest([]byte("other")) },
		"kind":              func(r *Receipt) { r.Transaction.Kind = KindX402 },
		"settlement": func(r *Receipt) {
			r.Transaction.Settlement = &Settlement{Network: "eip155:84532", Transaction: "0xabc"}
		},
		"no charge":        func(r *Receipt) { r.Charge = nil },
		"tampered mandate": func(r *Receipt) { m := *r.Mandate; m.Mandate.Scope.MaxAmount = "2000.00"; r.Mandate = &m },
	} {
		if _, err := mandateReceipt(t, change); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: signed, error %v", name, err)
		}
	}
	// A version 0 receipt cannot carry a mandate, and a receipt re-labelled
	// version 0 does not verify.
	var tree map[string]any
	if err := json.Unmarshal(data, &tree); err != nil {
		t.Fatal(err)
	}
	tree["receipt"].(map[string]any)["version"] = Version
	relabelled, _ := json.Marshal(tree)
	if _, err := Verify(relabelled, vectorKeys(vectorKey())); err == nil {
		t.Error("a mandate receipt relabelled version 0 verified")
	}
}
