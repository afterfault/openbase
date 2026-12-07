// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package safeaction

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestTransaction(t *testing.T) {
	jsonH := map[string]string{"Content-Type": "application/json; charset=utf-8"}
	formH := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	shop := "https://airline.example/api/orders"
	for _, c := range []struct {
		name, method, url string
		headers           map[string]string
		body              string
		want              string // kind source amount currency, or "" for none
		warn              bool
	}{
		{"schema.org order", "POST", shop, jsonH, `{"@type":"Order","totalPaymentDue":{"@type":"PriceSpecification","price":"120.00","priceCurrency":"USD"},"acceptedOffer":[{"@type":"Offer","price":60,"priceCurrency":"USD"},{"@type":"Offer","price":60,"priceCurrency":"USD"}]}`, "checkout schema.org 120.00 USD", false},
		{"schema.org offer", "POST", shop, jsonH, `{"@context":"https://schema.org","@type":["Offer"],"price":19.99,"priceCurrency":"EUR"}`, "checkout schema.org 19.99 EUR", false},
		{"schema.org url type", "POST", shop, jsonH, `{"@type":"https://schema.org/Order","totalPaymentDue":{"value":"5","currency":"GBP"}}`, "checkout schema.org 5.00 GBP", false},
		{"payment request total", "POST", shop, jsonH, `{"details":{"total":{"label":"Total","amount":{"currency":"USD","value":"42.10"}}}}`, "checkout payment-request 42.10 USD", false},
		{"checkout json total", "POST", shop, jsonH, `{"cart":"c1","total":"99.50","currency":"usd","items":[{"sku":"a","amount":"49.75","currency":"USD"},{"sku":"b","amount":"49.75","currency":"USD"}]}`, "checkout checkout-json 99.50 USD", false},
		{"usdc is not usd", "POST", shop, jsonH, `{"amount":"10","currency":"USDC"}`, "checkout checkout-json 10.000000 USDC", false},
		{"text/plain json", "POST", shop, map[string]string{"Content-Type": "text/plain"}, `{"amount":3,"currency":"JPY"}`, "checkout checkout-json 3 JPY", false},
		{"put", "PUT", shop, jsonH, `{"amount":"3.00","currency":"USD"}`, "checkout checkout-json 3.00 USD", false},
		{"stripe intent", "POST", "https://api.stripe.com/v1/payment_intents", formH, "amount=1999&currency=usd&payment_method_types[]=card", "payment_api stripe 19.99 USD", false},
		{"stripe zero-decimal", "POST", "https://api.stripe.com/v1/charges", formH, "amount=500&currency=jpy", "payment_api stripe 500 JPY", false},
		{"paypal order", "POST", "https://api-m.sandbox.paypal.com/v2/checkout/orders", jsonH, `{"intent":"CAPTURE","purchase_units":[{"amount":{"currency_code":"USD","value":"100.00"}}]}`, "payment_api paypal 100.00 USD", false},

		{"two totals disagree", "POST", shop, jsonH, `{"total":"10.00","currency":"USD","amount":"1000.00"}`, "", true},
		{"two currencies", "POST", shop, jsonH, `[{"amount":"10.00","currency":"USD"},{"amount":"10.00","currency":"EUR"}]`, "", true},
		{"order and pair disagree", "POST", shop, jsonH, `{"@type":"Order","totalPaymentDue":{"price":"1.00","priceCurrency":"USD"},"total":"500.00","currency":"USD"}`, "", true},
		{"fraction past the exponent", "POST", shop, jsonH, `{"amount":"10.001","currency":"USD"}`, "", true},
		{"exponent notation", "POST", shop, jsonH, `{"amount":1e3,"currency":"USD"}`, "", true},
		{"negative", "POST", shop, jsonH, `{"amount":-5,"currency":"USD"}`, "", true},
		{"zero", "POST", shop, jsonH, `{"amount":"0","currency":"USD"}`, "", true},
		{"unknown currency", "POST", shop, jsonH, `{"amount":"5","currency":"BTC"}`, "", true},
		{"offer without currency", "POST", shop, jsonH, `{"@type":"Offer","price":"5"}`, "", true},
		{"stripe without currency", "POST", "https://api.stripe.com/v1/payment_intents", formH, "amount=1999", "", true},
		{"stripe twice", "POST", "https://api.stripe.com/v1/payment_intents", formH, "amount=1&amount=1999&currency=usd", "", true},
		{"paypal two units", "POST", "https://api-m.paypal.com/v2/checkout/orders", jsonH, `{"purchase_units":[{"amount":{"currency_code":"USD","value":"1.00"}},{"amount":{"currency_code":"USD","value":"2.00"}}]}`, "", true},
		{"past int64", "POST", shop, jsonH, `{"amount":"99999999999999999999","currency":"USD"}`, "", true},
		{"stripe past int64", "POST", "https://api.stripe.com/v1/payment_intents", formH, "amount=99999999999999999999&currency=usd", "", true},
		{"stripe decimal in minor units", "POST", "https://api.stripe.com/v1/payment_intents", formH, "amount=19.99&currency=usd", "", true},
		{"stripe negative", "POST", "https://api.stripe.com/v1/payment_intents", formH, "amount=-100&currency=usd", "", true},
		{"too deep", "POST", shop, jsonH, strings.Repeat("[", 40) + `{"amount":"5","currency":"USD"}` + strings.Repeat("]", 40), "", true},

		{"get", "GET", shop, jsonH, `{"amount":"5","currency":"USD"}`, "", false},
		{"no currency key", "POST", shop, jsonH, `{"total":120}`, "", false},
		{"not json", "POST", shop, formH, "total=5&currency=USD", "", false},
		{"page text is not read", "POST", shop, map[string]string{"Content-Type": "text/html"}, "<p>Total: $5.00 USD</p>", "", false},
		{"trailing json", "POST", shop, jsonH, `{"amount":"5","currency":"USD"}{"amount":"500","currency":"USD"}`, "", false},
		{"ftp", "POST", "ftp://airline.example/x", jsonH, `{"amount":"5","currency":"USD"}`, "", false},
	} {
		tx, warn := Transaction(c.method, c.url, c.headers, []byte(c.body))
		got := ""
		if tx != nil {
			got = tx.Kind + " " + tx.Source + " " + tx.Amount + " " + tx.Currency
			if tx.Origin != "https://airline.example" && !strings.Contains(c.url, "stripe") && !strings.Contains(c.url, "paypal") {
				t.Errorf("%s: origin %q", c.name, tx.Origin)
			}
		}
		if got != c.want || (warn != "") != c.warn {
			t.Errorf("%s: got %q warn %q, want %q warn %v", c.name, got, warn, c.want, c.warn)
		}
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestX402(t *testing.T) {
	const usdc = "0x036CbD53842c5426634e7929541eC2318f3dCF7e"
	v2 := `{"x402Version":2,"error":"PAYMENT-SIGNATURE header is required","resource":{"url":"https://api.example/weather","mimeType":"application/json"},"accepts":[
		{"scheme":"upto","network":"eip155:84532","amount":"1","asset":"` + usdc + `","payTo":"0xpay"},
		{"scheme":"exact","network":"eip155:1","amount":"1","asset":"0xdead","payTo":"0xpay"},
		{"scheme":"exact","network":"eip155:84532","amount":"10000","asset":"` + usdc + `","payTo":"0x209693Bc6afc0C5328bA36FaF03C514EF312287C","maxTimeoutSeconds":60,"extra":{"name":"USDC","version":"2"}}]}`
	tx, err := X402("https://api.example/weather?city=x", b64(v2), nil)
	if err != nil {
		t.Fatal(err)
	}
	if tx.Kind != "x402" || tx.Amount != "0.010000" || tx.Currency != "USDC" || tx.Origin != "https://api.example" || tx.X402.Version != 2 ||
		tx.X402.Atomic != "10000" || !strings.Contains(string(tx.X402.Requirement), `"payTo":"0x209693Bc6afc0C5328bA36FaF03C514EF312287C"`) {
		t.Fatalf("v2: %+v %+v", tx, tx.X402)
	}
	v1 := `{"x402Version":1,"error":"X-PAYMENT header is required","accepts":[{"scheme":"exact","network":"base-sepolia","maxAmountRequired":"2500000","resource":"https://api.example/r","payTo":"0xpay","asset":"` + usdc + `","maxTimeoutSeconds":60}]}`
	tx, err = X402("https://api.example/r", "", []byte(v1))
	if err != nil || tx.Amount != "2.500000" || tx.X402.Version != 1 {
		t.Fatalf("v1: %+v %v", tx, err)
	}
	for name, c := range map[string]struct{ header, body string }{
		"unknown asset":            {b64(`{"x402Version":2,"accepts":[{"scheme":"exact","network":"eip155:84532","amount":"1","asset":"0x0000000000000000000000000000000000000001","payTo":"0xp"}]}`), ""},
		"asset on another network": {b64(`{"x402Version":2,"accepts":[{"scheme":"exact","network":"eip155:1","amount":"1","asset":"` + usdc + `","payTo":"0xp"}]}`), ""},
		"fractional atomic":        {b64(`{"x402Version":2,"accepts":[{"scheme":"exact","network":"eip155:84532","amount":"1.5","asset":"` + usdc + `","payTo":"0xp"}]}`), ""},
		"zero":                     {b64(`{"x402Version":2,"accepts":[{"scheme":"exact","network":"eip155:84532","amount":"0","asset":"` + usdc + `","payTo":"0xp"}]}`), ""},
		"no pay to":                {b64(`{"x402Version":2,"accepts":[{"scheme":"exact","network":"eip155:84532","amount":"5","asset":"` + usdc + `"}]}`), ""},
		"version mismatch":         {b64(`{"x402Version":1,"accepts":[{"scheme":"exact","network":"eip155:84532","amount":"5","asset":"` + usdc + `","payTo":"0xp"}]}`), ""},
		"not base64":               {"%%%", ""},
		"plain 402":                {"", "Payment required"},
		"v2 shape in body":         {"", `{"x402Version":2,"accepts":[]}`},
	} {
		if tx, err := X402("https://api.example/r", c.header, []byte(c.body)); err == nil {
			t.Errorf("%s: read %+v", name, tx)
		}
	}
	s := X402Settlement(b64(`{"success":true,"transaction":"0xabc","network":"eip155:84532","payer":"0xme"}`))
	if s == nil || !s.Success || s.Transaction != "0xabc" || s.Network != "eip155:84532" {
		t.Fatalf("settlement %+v", s)
	}
	if X402Settlement("nope") != nil {
		t.Fatal("bad settlement read")
	}
}
