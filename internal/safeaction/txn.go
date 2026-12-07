// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package safeaction

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"net/url"
	"strings"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/receipt"
)

// Payments (docs/mandates.md): a held request's amount is read only from
// structured data in the request itself, never from text on the page, so
// a page cannot talk a mandate into a payment. Anything ambiguous reads as
// no amount, and the request waits for a person.

// Transaction sources.
const (
	SourceSchemaOrg      = "schema.org"
	SourcePaymentRequest = "payment-request"
	SourceCheckoutJSON   = "checkout-json"
	SourceStripe         = "stripe"
	SourcePayPal         = "paypal"
	SourceX402           = "x402"
)

// Limits of the payment reader.
const (
	txnMaxBody  = 256 << 10
	txnMaxDepth = 32
	txnMaxNodes = 20000
)

// WarnNoAmount is the warning on a request that looks like a payment whose
// amount could not be read unambiguously.
const WarnNoAmount = "looks like a payment, but its amount and currency could not be read unambiguously from structured data; no mandate can approve it"

type candidate struct {
	kind, source, currency string
	minor                  int64
	depth                  int
}

// Transaction reads the payment a state-changing request makes from its
// structured body: a known payment API (Stripe payment intents and
// charges, PayPal orders), a schema.org Order or Offer, a
// PaymentRequest-style total, or a checkout JSON total with its currency.
// It returns nil and WarnNoAmount when the request looks like a payment but
// its amount is ambiguous (two different totals, no currency, an unknown
// currency, a fraction a currency does not have, zero), and nil and ""
// when it does not look like one. JSON amounts are read as major units,
// never as minor ones, so a misread can only overstate a payment.
func Transaction(method, rawURL string, headers map[string]string, body []byte) (*contract.ActionTransaction, string) {
	origin := receipt.OriginOf(rawURL)
	switch strings.ToUpper(method) {
	case "POST", "PUT", "PATCH":
	default:
		return nil, ""
	}
	u, err := url.Parse(rawURL)
	if origin == "" || err != nil || len(body) == 0 || len(body) > txnMaxBody {
		return nil, ""
	}
	ctype, _, _ := mime.ParseMediaType(header(headers, "Content-Type"))
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	var cands []candidate
	seen := false
	switch {
	case host == "api.stripe.com" && (u.Path == "/v1/payment_intents" || u.Path == "/v1/charges"):
		seen = true
		if c, ok := stripeAmount(body); ok {
			cands = append(cands, c)
		}
	case (host == "api-m.paypal.com" || host == "api-m.sandbox.paypal.com") && u.Path == "/v2/checkout/orders":
		seen = true
		if c, ok := paypalAmount(body); ok {
			cands = append(cands, c)
		}
	case ctype == "application/json" || strings.HasSuffix(ctype, "+json") || (ctype == "" || ctype == "text/plain") && json.Valid(body):
		v, err := decodeJSON(body)
		if err != nil {
			return nil, ""
		}
		w := &txnWalker{}
		w.walk(v, 0)
		if w.tooBig {
			return nil, WarnNoAmount
		}
		cands, seen = w.cands, w.seen
	}
	if len(cands) == 0 {
		if seen {
			return nil, WarnNoAmount
		}
		return nil, ""
	}
	// The shallowest candidates are the request's own total; deeper ones
	// are its line items.
	top := cands[0].depth
	for _, c := range cands {
		top = min(top, c.depth)
	}
	var pick *candidate
	for i := range cands {
		c := &cands[i]
		if c.depth != top {
			continue
		}
		if pick == nil {
			pick = c
		} else if c.currency != pick.currency || c.minor != pick.minor {
			return nil, WarnNoAmount
		}
	}
	if pick.minor <= 0 {
		return nil, WarnNoAmount
	}
	return &contract.ActionTransaction{Kind: pick.kind, Source: pick.source, Origin: origin,
		Amount: receipt.FormatAmount(pick.minor, pick.currency), Currency: pick.currency}, ""
}

func decodeJSON(body []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if d.More() {
		return nil, errors.New("trailing data")
	}
	return v, nil
}

// stripeAmount reads a Stripe payment intent or charge: amount in minor
// units and currency, each exactly once.
func stripeAmount(body []byte) (candidate, bool) {
	q, err := url.ParseQuery(string(body))
	if err != nil || len(q["amount"]) != 1 || len(q["currency"]) != 1 {
		return candidate{}, false
	}
	cur := strings.ToUpper(q.Get("currency"))
	n, err := receipt.MinorAmount(q.Get("amount"), cur)
	if err != nil {
		return candidate{}, false
	}
	return candidate{kind: receipt.KindPaymentAPI, source: SourceStripe, currency: cur, minor: n}, true
}

// paypalAmount reads a PayPal order: exactly one purchase unit's amount.
func paypalAmount(body []byte) (candidate, bool) {
	v, err := decodeJSON(body)
	if err != nil {
		return candidate{}, false
	}
	o, _ := v.(map[string]any)
	units, _ := o["purchase_units"].([]any)
	if len(units) != 1 {
		return candidate{}, false
	}
	unit, _ := units[0].(map[string]any)
	amount, _ := unit["amount"].(map[string]any)
	cur, _ := amount["currency_code"].(string)
	c, ok := major(amount["value"], cur)
	c.kind, c.source = receipt.KindPaymentAPI, SourcePayPal
	return c, ok
}

// major reads a JSON amount in major units: a number or a decimal string.
func major(v any, currency string) (candidate, bool) {
	var s string
	switch x := v.(type) {
	case json.Number:
		s = x.String()
	case string:
		s = x
	default:
		return candidate{}, false
	}
	cur := strings.ToUpper(strings.TrimSpace(currency))
	n, err := receipt.ParseAmount(s, cur)
	if err != nil {
		return candidate{}, false
	}
	return candidate{currency: cur, minor: n}, true
}

// txnWalker finds the payment shapes in a JSON body.
type txnWalker struct {
	cands  []candidate
	seen   bool
	tooBig bool // nested or large past the limits: read as ambiguous
	nodes  int
}

var (
	amountKeys   = []string{"total", "amount", "totalAmount", "total_amount", "grandTotal", "grand_total"}
	currencyKeys = []string{"currency", "currencyCode", "currency_code"}
)

func (w *txnWalker) add(c candidate, ok bool, kind, source string, depth int) {
	w.seen = true
	if ok {
		c.kind, c.source, c.depth = kind, source, depth
		w.cands = append(w.cands, c)
	}
}

func (w *txnWalker) walk(v any, depth int) {
	w.nodes++
	if depth > txnMaxDepth || w.nodes > txnMaxNodes {
		w.tooBig = true
		return
	}
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			w.walk(e, depth+1)
		}
	case map[string]any:
		descend := true
		if typ := schemaType(x); typ == "Order" || typ == "Offer" {
			if typ == "Order" {
				if due, ok := x["totalPaymentDue"].(map[string]any); ok {
					c, ok := priceOf(due)
					w.addPrice(c, ok, depth)
					descend = false // its line items are not separate payments
				}
			} else if _, ok := x["price"]; ok {
				c, ok := priceOf(x)
				w.addPrice(c, ok, depth)
			}
		}
		if total, ok := x["total"].(map[string]any); ok {
			if amount, ok := total["amount"].(map[string]any); ok {
				cur, _ := amount["currency"].(string)
				c, ok := major(amount["value"], cur)
				w.add(c, ok, receipt.KindCheckout, SourcePaymentRequest, depth)
			}
		}
		if cur, ok := pick(x, currencyKeys); ok {
			if s, ok := cur.(string); ok {
				for _, k := range amountKeys {
					if a, ok := x[k]; ok {
						if _, nested := a.(map[string]any); nested {
							continue
						}
						c, ok := major(a, s)
						w.add(c, ok, receipt.KindCheckout, SourceCheckoutJSON, depth)
					}
				}
			}
		}
		if descend {
			for _, e := range x {
				w.walk(e, depth+1)
			}
		}
	}
}

// addPrice adds a schema.org price.
func (w *txnWalker) addPrice(c candidate, ok bool, depth int) {
	w.add(c, ok, receipt.KindCheckout, SourceSchemaOrg, depth)
}

func pick(o map[string]any, keys []string) (any, bool) {
	for _, k := range keys {
		if v, ok := o[k]; ok {
			return v, true
		}
	}
	return nil, false
}

// schemaType is an object's schema.org @type: "Order" for "Order",
// "schema:Order", "https://schema.org/Order" or a list holding one.
func schemaType(o map[string]any) string {
	var types []string
	switch t := o["@type"].(type) {
	case string:
		types = []string{t}
	case []any:
		for _, e := range t {
			if s, ok := e.(string); ok {
				types = append(types, s)
			}
		}
	}
	for _, t := range types {
		t = strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(t, "https://schema.org/"), "http://schema.org/"), "schema:")
		if t == "Order" || t == "Offer" {
			return t
		}
	}
	return ""
}

// priceOf reads a schema.org price: price (or value) with priceCurrency
// (or currency).
func priceOf(o map[string]any) (candidate, bool) {
	p, ok := o["price"]
	if !ok {
		p = o["value"]
	}
	cur, ok := o["priceCurrency"].(string)
	if !ok {
		cur, _ = o["currency"].(string)
	}
	return major(p, cur)
}

// x402 assets: the tokens an x402 requirement may be paid in, by network
// and contract address, with the currency a mandate names them by. A
// requirement in any other asset is not read.
var x402Assets = map[string]string{
	"eip155:84532|0x036cbd53842c5426634e7929541ec2318f3dcf7e": "USDC", // Base Sepolia (testnet)
	"base-sepolia|0x036cbd53842c5426634e7929541ec2318f3dcf7e": "USDC",
	"eip155:8453|0x833589fcd6edb6e08f4c7c32d4f71b54bda02913":  "USDC", // Base
	"base|0x833589fcd6edb6e08f4c7c32d4f71b54bda02913":         "USDC",
}

// X402 header names, by x402 version.
const (
	X402Required        = "PAYMENT-REQUIRED"
	X402Signature       = "PAYMENT-SIGNATURE"
	X402Response        = "PAYMENT-RESPONSE"
	X402SignatureV1     = "X-PAYMENT"
	X402ResponseV1      = "X-PAYMENT-RESPONSE"
	x402MaxHeader       = 16 << 10
	x402MaxRequirements = 16
)

// ErrNoX402 is a 402 response that is not an x402 payment request this
// reader can pay: no requirement in a known asset with the exact scheme.
var ErrNoX402 = errors.New("no x402 payment requirement in a known asset")

// X402 reads the payment request of an HTTP 402 response to rawURL: the
// base64 JSON PAYMENT-REQUIRED header (x402 version 2), else the JSON
// body (version 1). It picks the first requirement with the exact scheme
// in a known asset.
func X402(rawURL, required string, body []byte) (*contract.ActionTransaction, error) {
	origin := receipt.OriginOf(rawURL)
	if origin == "" {
		return nil, ErrNoX402
	}
	var doc struct {
		Version int               `json:"x402Version"`
		Accepts []json.RawMessage `json:"accepts"`
	}
	switch {
	case required != "":
		if len(required) > x402MaxHeader {
			return nil, ErrNoX402
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(required))
		if err != nil {
			raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(strings.TrimSpace(required), "="))
		}
		if err != nil || json.Unmarshal(raw, &doc) != nil || doc.Version != 2 {
			return nil, ErrNoX402
		}
	default:
		if len(body) > txnMaxBody || json.Unmarshal(body, &doc) != nil || doc.Version != 1 {
			return nil, ErrNoX402
		}
	}
	if len(doc.Accepts) > x402MaxRequirements {
		return nil, ErrNoX402
	}
	for _, raw := range doc.Accepts {
		var r struct {
			Scheme            string `json:"scheme"`
			Network           string `json:"network"`
			Amount            string `json:"amount"`
			MaxAmountRequired string `json:"maxAmountRequired"`
			Asset             string `json:"asset"`
			PayTo             string `json:"payTo"`
		}
		if json.Unmarshal(raw, &r) != nil || r.Scheme != "exact" || r.PayTo == "" || len(r.PayTo) > 128 {
			continue
		}
		cur, ok := x402Assets[r.Network+"|"+strings.ToLower(r.Asset)]
		if !ok {
			continue
		}
		atomic := r.Amount
		if doc.Version == 1 {
			atomic = r.MaxAmountRequired
		}
		n, err := receipt.MinorAmount(atomic, cur)
		if err != nil || n <= 0 {
			continue
		}
		var compact bytes.Buffer
		if json.Compact(&compact, raw) != nil {
			continue
		}
		return &contract.ActionTransaction{Kind: receipt.KindX402, Source: SourceX402, Origin: origin, Amount: receipt.FormatAmount(n, cur), Currency: cur,
			X402: &contract.X402Payment{Version: doc.Version, Scheme: r.Scheme, Network: r.Network, Asset: r.Asset, PayTo: r.PayTo, Atomic: atomic,
				Requirement: json.RawMessage(compact.Bytes())}}, nil
	}
	return nil, ErrNoX402
}

// X402Settlement reads an x402 settlement header (base64 JSON); nil when
// it does not parse.
func X402Settlement(value string) *contract.ActionSettlement {
	if value == "" || len(value) > x402MaxHeader {
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil {
		return nil
	}
	var s struct {
		Success     bool   `json:"success"`
		Network     string `json:"network"`
		Transaction string `json:"transaction"`
		Payer       string `json:"payer"`
	}
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	clean := func(v string) string { return receipt.Text(v, 128) }
	return &contract.ActionSettlement{Success: s.Success, Network: clean(s.Network), Transaction: clean(s.Transaction), Payer: clean(s.Payer)}
}
