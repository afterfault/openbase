// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package receipt

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Mandates (docs/mandates.md): a person signs, with their own Ed25519 key,
// a bounded permission to pay (where, how much in total and per payment,
// how many times, until when). The control plane approves a held payment
// only within those bounds and records the mandate in the payment's
// receipt (version openbase.receipt/v1), so a verifier can check the
// bounds offline against the person's signature.
const (
	MandateVersion = "openbase.mandate/v0"
	// VersionMandate is the receipt version of a payment approved by a
	// mandate: version 0 plus the mandate, the charge and the transaction.
	VersionMandate = "openbase.receipt/v1"
	mandateContext = "openbase-mandate-v0\n"
	// MaxMandateOrigins is the most origins one mandate names.
	MaxMandateOrigins = 32
	// MaxMandateDuration is the longest window a mandate may be valid for.
	MaxMandateDuration = 366 * 24 * time.Hour
	// MaxMandateCount is the most payments one mandate may allow.
	MaxMandateCount = 10000
	// maxMinor bounds every amount, in minor units, far from int64 overflow.
	maxMinor = 1_000_000_000_000_000
)

// Transaction kinds: what a held request is. checkout is a merchant's own
// order request (schema.org Order or Offer, a PaymentRequest-style total,
// or a checkout JSON total), payment_api a call to a known payment API
// (Stripe, PayPal), x402 an HTTP 402 payment (x402.org).
const (
	KindCheckout   = "checkout"
	KindPaymentAPI = "payment_api"
	KindX402       = "x402"
)

var (
	mandateIDPattern = regexp.MustCompile(`^mdt_[0-9a-f]{32}$`)
	amountPattern    = regexp.MustCompile(`^(0|[1-9][0-9]{0,17})(\.[0-9]{1,18})?$`)
	labelPattern     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	portPattern      = regexp.MustCompile(`^[1-9][0-9]{0,4}$`)
)

// MandateEnvelope is a mandate file: the mandate and the person's
// signature over it.
type MandateEnvelope struct {
	Mandate   Mandate   `json:"mandate"`
	Signature Signature `json:"signature"`
}

// Mandate is the signed body. Times are TimeFormat; amounts are decimal
// strings in Scope.Currency, written the way FormatAmount writes them.
type Mandate struct {
	Version     string       `json:"version"`
	ID          string       `json:"id"`
	Project     string       `json:"project"`
	IssuedAt    string       `json:"issuedAt"`
	NotBefore   string       `json:"notBefore"`
	NotAfter    string       `json:"notAfter"`
	User        JWK          `json:"user"`
	Scope       MandateScope `json:"scope"`
	Description string       `json:"description,omitempty"`
}

// MandateScope bounds the payments a mandate allows. Origins are
// scheme://host[:port] origins, or scheme://*.host[:port] for the hosts
// under one (never the host itself); Actions are transaction kinds.
type MandateScope struct {
	Origins        []string `json:"origins"`
	Actions        []string `json:"actions"`
	Currency       string   `json:"currency"`
	MaxAmount      string   `json:"maxAmount"`
	PerTransaction string   `json:"perTransaction"`
	MaxCount       int      `json:"maxCount"`
}

// Charge is what one payment took from its mandate: the mandate's spend
// before and after it (in the mandate's currency) and which use it was.
type Charge struct {
	SpentBefore string `json:"spentBefore"`
	SpentAfter  string `json:"spentAfter"`
	Use         int    `json:"use"`
}

// Transaction is the structured payment a mandate approved. Amount and
// currency come only from structured data (Source names it); OrderID only
// from the response's JSON or Location; RequestDigest is the receipt's
// action.requestDigest.
type Transaction struct {
	Kind           string      `json:"kind"`
	Source         string      `json:"source"`
	MerchantOrigin string      `json:"merchantOrigin"`
	Amount         string      `json:"amount"`
	Currency       string      `json:"currency"`
	OrderID        string      `json:"orderId,omitempty"`
	RequestDigest  string      `json:"requestDigest"`
	Settlement     *Settlement `json:"settlement,omitempty"`
}

// Settlement is an x402 payment's settlement as the resource server
// reported it (its PAYMENT-RESPONSE header).
type Settlement struct {
	Network     string `json:"network"`
	Transaction string `json:"transaction"`
	Payer       string `json:"payer,omitempty"`
}

// currencyExponents are the minor-unit exponents of the currencies a
// mandate may name: ISO 4217 codes, and USDC and EURC (6 decimals). A
// currency not listed cannot be used, so an amount is never read with a
// guessed exponent.
var currencyExponents = func() map[string]int {
	m := map[string]int{"USDC": 6, "EURC": 6}
	for _, c := range strings.Fields("BIF CLP DJF GNF ISK JPY KMF KRW PYG RWF UGX VND VUV XAF XOF XPF") {
		m[c] = 0
	}
	for _, c := range strings.Fields("BHD IQD JOD KWD LYD OMR TND") {
		m[c] = 3
	}
	for _, c := range strings.Fields(`AED ARS AUD BDT BGN BRL CAD CHF CNY COP CZK DKK EGP EUR GBP GEL GHS HKD HUF IDR ILS INR
		KES KZT LKR MAD MXN MYR NGN NOK NZD PEN PHP PKR PLN QAR RON RSD RUB SAR SEK SGD THB TRY TWD UAH USD UYU VES ZAR`) {
		m[c] = 2
	}
	return m
}()

// CurrencyExponent is the number of minor-unit digits of a currency code
// (upper case), false for a code mandates do not know.
func CurrencyExponent(code string) (int, bool) {
	e, ok := currencyExponents[code]
	return e, ok
}

// ParseAmount reads a non-negative decimal amount in currency into minor
// units. Trailing zeros past the currency's exponent are accepted; any
// other digit there is an error, so an amount is never rounded.
func ParseAmount(s, currency string) (int64, error) {
	exp, ok := CurrencyExponent(currency)
	if !ok {
		return 0, fmt.Errorf("currency %q is not one mandates know", currency)
	}
	if !amountPattern.MatchString(s) {
		return 0, fmt.Errorf("amount %q is not a plain decimal number", s)
	}
	whole, frac, _ := strings.Cut(s, ".")
	frac = strings.TrimRight(frac, "0")
	if len(frac) > exp {
		return 0, fmt.Errorf("amount %q has more decimals than %s has", s, currency)
	}
	frac += strings.Repeat("0", exp-len(frac))
	n, err := strconv.ParseInt(whole+frac, 10, 64)
	if err != nil || n > maxMinor {
		return 0, fmt.Errorf("amount %q is too large", s)
	}
	return n, nil
}

// MinorAmount reads an integer count of minor units (as payment APIs and
// x402 write amounts) in currency.
func MinorAmount(s, currency string) (int64, error) {
	if _, ok := CurrencyExponent(currency); !ok {
		return 0, fmt.Errorf("currency %q is not one mandates know", currency)
	}
	if !isInteger(s) || strings.HasPrefix(s, "-") || len(s) > 18 {
		return 0, fmt.Errorf("amount %q is not a count of minor units", s)
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n > maxMinor {
		return 0, fmt.Errorf("amount %q is too large", s)
	}
	return n, nil
}

// FormatAmount writes minor units of currency as the canonical decimal
// string: every minor digit, no leading zeros ("12.50", "1000", "0.010000").
func FormatAmount(minor int64, currency string) string {
	exp, _ := CurrencyExponent(currency)
	s := strconv.FormatInt(minor, 10)
	if exp == 0 {
		return s
	}
	if len(s) <= exp {
		s = strings.Repeat("0", exp-len(s)+1) + s
	}
	return s[:len(s)-exp] + "." + s[len(s)-exp:]
}

// canonicalAmount reads an amount that must be written canonically.
func canonicalAmount(name, s, currency string) (int64, error) {
	n, err := ParseAmount(s, currency)
	if err != nil {
		return 0, invalid("%s: %v", name, err)
	}
	if FormatAmount(n, currency) != s {
		return 0, invalid("%s %q is not written as %q", name, s, FormatAmount(n, currency))
	}
	return n, nil
}

// OriginOf is the origin of an http(s) URL as mandates compare it: the
// scheme and host lower-cased, a trailing dot and the scheme's default
// port dropped. "" when raw is not an http(s) URL with a host.
func OriginOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if p := u.Port(); p != "" && (scheme != "https" || p != "443") && (scheme != "http" || p != "80") {
		host += ":" + p
	}
	return scheme + "://" + host
}

// originRule is one parsed scope origin.
type originRule struct {
	scheme, port string
	labels       []string // the host's labels; nil for an IP literal
	host         string
	wild         bool
}

// parseOrigin reads a scope entry: scheme://host[:port] or
// scheme://*.host[:port], with a canonical host (lower case, A-labels, no
// trailing dot) and no default port.
func parseOrigin(s string) (originRule, error) {
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok || (scheme != "https" && scheme != "http") || rest == "" || strings.ContainsAny(rest, "/?#@\\ ") {
		return originRule{}, fmt.Errorf("origin %q is not scheme://host[:port]", s)
	}
	r := originRule{scheme: scheme}
	if h, ok := strings.CutPrefix(rest, "*."); ok {
		r.wild, rest = true, h
	}
	host, port := rest, ""
	if i := strings.LastIndexByte(rest, ':'); i >= 0 && !strings.HasSuffix(rest, "]") {
		host, port = rest[:i], rest[i+1:]
		n, err := strconv.Atoi(port)
		if !portPattern.MatchString(port) || err != nil || n > 65535 || (scheme == "https" && n == 443) || (scheme == "http" && n == 80) {
			return originRule{}, fmt.Errorf("origin %q has a port that is not 1-65535 or is the scheme's default", s)
		}
	}
	r.port, r.host = port, host
	if strings.HasPrefix(host, "[") {
		if r.wild || !strings.HasSuffix(host, "]") || !strings.Contains(host, ":") {
			return originRule{}, fmt.Errorf("origin %q has an invalid host", s)
		}
		return r, nil
	}
	r.labels = strings.Split(host, ".")
	if len(host) > 253 {
		return originRule{}, fmt.Errorf("origin %q has a host longer than 253 bytes", s)
	}
	for _, l := range r.labels {
		if !labelPattern.MatchString(l) {
			return originRule{}, fmt.Errorf("origin %q has a host that is not lower-case ASCII (punycode) labels", s)
		}
	}
	if r.wild && len(r.labels) < 2 {
		return originRule{}, fmt.Errorf("origin %q is a wildcard over a top-level domain", s)
	}
	return r, nil
}

// matches reports whether a canonical origin (OriginOf) is in the rule:
// the same scheme and port, and the same host, or for a wildcard a host
// with more labels whose last ones are the rule's.
func (r originRule) matches(origin string) bool {
	o, err := parseOrigin(origin)
	if err != nil || o.wild || o.scheme != r.scheme || o.port != r.port {
		return false
	}
	if !r.wild {
		return o.host == r.host
	}
	if o.labels == nil || len(o.labels) <= len(r.labels) {
		return false
	}
	return slices.Equal(o.labels[len(o.labels)-len(r.labels):], r.labels)
}

// InScope reports whether origin (as OriginOf writes it) is one the scope
// names.
func (s MandateScope) InScope(origin string) bool {
	for _, e := range s.Origins {
		r, err := parseOrigin(e)
		if err == nil && r.matches(origin) {
			return true
		}
	}
	return false
}

// UserKey is the mandate's signing key, from its user JWK.
func (m Mandate) UserKey() (string, ed25519.PublicKey, error) {
	if m.User.Kid != "" || m.User.Nbf != 0 || m.User.Exp != 0 {
		return "", nil, errors.New("user key must be a bare Ed25519 JWK (kty, crv, x)")
	}
	kid, k, err := m.User.key()
	if err != nil {
		return "", nil, err
	}
	return kid, k.Public, nil
}

// CheckMandate checks a mandate's form: every field, the window, the
// scope, and that its amounts are canonical and consistent.
func CheckMandate(m Mandate) error {
	if m.Version != MandateVersion {
		return invalid("mandate version %q is not %s", m.Version, MandateVersion)
	}
	if !mandateIDPattern.MatchString(m.ID) {
		return invalid("mandate id %q is not mdt_ and 32 hex digits", m.ID)
	}
	if err := checkText("mandate project", m.Project, true); err != nil {
		return err
	}
	if err := checkText("mandate description", m.Description, false); err != nil {
		return err
	}
	issued, err := ParseTime(m.IssuedAt)
	if err != nil {
		return invalid("mandate issuedAt: %v", err)
	}
	from, err := ParseTime(m.NotBefore)
	if err != nil {
		return invalid("mandate notBefore: %v", err)
	}
	until, err := ParseTime(m.NotAfter)
	if err != nil {
		return invalid("mandate notAfter: %v", err)
	}
	if !until.After(from) || until.Sub(from) > MaxMandateDuration || !issued.Before(until) {
		return invalid("mandate window must end after it starts and after issuedAt, and last at most %s", MaxMandateDuration)
	}
	if _, _, err := m.UserKey(); err != nil {
		return invalid("mandate user: %v", err)
	}
	s := m.Scope
	if len(s.Origins) == 0 || len(s.Origins) > MaxMandateOrigins {
		return invalid("mandate scope names 1 to %d origins", MaxMandateOrigins)
	}
	for i, o := range s.Origins {
		if _, err := parseOrigin(o); err != nil {
			return invalid("mandate scope: %v", err)
		}
		if slices.Contains(s.Origins[:i], o) {
			return invalid("mandate scope names origin %q twice", o)
		}
	}
	if len(s.Actions) == 0 || len(s.Actions) > 3 {
		return invalid("mandate scope names 1 to 3 actions")
	}
	for i, a := range s.Actions {
		if a != KindCheckout && a != KindPaymentAPI && a != KindX402 {
			return invalid("mandate scope action %q is not checkout, payment_api or x402", a)
		}
		if slices.Contains(s.Actions[:i], a) {
			return invalid("mandate scope names action %q twice", a)
		}
	}
	if _, ok := CurrencyExponent(s.Currency); !ok {
		return invalid("mandate currency %q is not one mandates know", s.Currency)
	}
	limit, err := canonicalAmount("mandate maxAmount", s.MaxAmount, s.Currency)
	if err != nil {
		return err
	}
	per, err := canonicalAmount("mandate perTransaction", s.PerTransaction, s.Currency)
	if err != nil {
		return err
	}
	if limit <= 0 || per <= 0 || per > limit {
		return invalid("mandate amounts must be above zero, with perTransaction at most maxAmount")
	}
	if s.MaxCount < 1 || s.MaxCount > MaxMandateCount {
		return invalid("mandate maxCount must be 1 to %d", MaxMandateCount)
	}
	return nil
}

// SignMandate signs a mandate with the person's key, setting its version
// and user key, after checking it.
func SignMandate(priv ed25519.PrivateKey, m Mandate) (MandateEnvelope, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return MandateEnvelope{}, errors.New("mandate signing key must be an Ed25519 private key")
	}
	m.Version = MandateVersion
	m.User = JWK{Kty: "OKP", Crv: "Ed25519", X: base64.RawURLEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))}
	if err := CheckMandate(m); err != nil {
		return MandateEnvelope{}, err
	}
	sig, err := sign(priv, mandateContext, m)
	return MandateEnvelope{Mandate: m, Signature: sig}, err
}

// VerifyMandate checks a mandate's form and that its own user key signed
// it. Whether that key is one to trust is the caller's to decide.
func VerifyMandate(e MandateEnvelope) error {
	if err := CheckMandate(e.Mandate); err != nil {
		return err
	}
	kid, pub, _ := e.Mandate.UserKey()
	if e.Signature.KeyID != kid {
		return invalid("mandate signature key %q is not the mandate's user key", e.Signature.KeyID)
	}
	if err := verifySig(KeySet{kid: {Public: pub}}, e.Signature, mandateContext, e.Mandate, time.Time{}); err != nil {
		return fmt.Errorf("%w: mandate signature: %w", ErrInvalid, err)
	}
	return nil
}

// DecodeMandate reads a mandate file as strictly as Decode reads a
// receipt, and verifies its signature.
func DecodeMandate(data []byte) (MandateEnvelope, error) {
	var e MandateEnvelope
	if err := strictDecode(data, &e); err != nil {
		return MandateEnvelope{}, err
	}
	return e, VerifyMandate(e)
}

// strictDecode decodes data into v, refusing unknown members and any
// member re-encoding would not give back.
func strictDecode(data []byte, v any) error {
	want, err := Parse(data)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	wantBytes, err := Canonical(want)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	got, err := CanonicalOf(v)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if !bytes.Equal(got, wantBytes) {
		return fmt.Errorf("%w: the file holds members it does not have, or empty optional ones", ErrInvalid)
	}
	return nil
}

// Bounds is a payment checked against a mandate: what Allows needs.
type Bounds struct {
	At       time.Time
	Kind     string
	Origin   string
	Currency string
	Amount   int64 // minor units
}

// Allows reports why a mandate does not allow a payment ("" when it
// does), spend and count aside: the window, the kind, the origin, the
// currency and the per-payment cap.
func (m Mandate) Allows(b Bounds) string {
	from, _ := ParseTime(m.NotBefore)
	until, _ := ParseTime(m.NotAfter)
	per, err := ParseAmount(m.Scope.PerTransaction, m.Scope.Currency)
	switch {
	case err != nil:
		return "the mandate's perTransaction does not parse"
	case b.At.Before(from):
		return "the mandate is not valid yet"
	case !b.At.Before(until):
		return "the mandate has expired"
	case !slices.Contains(m.Scope.Actions, b.Kind):
		return "the mandate does not allow " + b.Kind + " payments"
	case !m.Scope.InScope(b.Origin):
		return "the merchant origin is not in the mandate's scope"
	case b.Currency != m.Scope.Currency:
		return "the payment is in " + b.Currency + ", the mandate in " + m.Scope.Currency
	case b.Amount <= 0:
		return "the payment amount is not above zero"
	case b.Amount > per:
		return "the payment is above the mandate's per-transaction cap"
	}
	return ""
}

// checkMandateReceipt checks what a receipt of version VersionMandate
// adds: the mandate (form and the person's signature), and that the
// payment it records was within the mandate's bounds.
func checkMandateReceipt(r Receipt) error {
	if r.Mandate == nil || r.Charge == nil || r.Transaction == nil {
		return invalid("a %s receipt has a mandate, a charge and a transaction", VersionMandate)
	}
	if err := VerifyMandate(*r.Mandate); err != nil {
		return err
	}
	m, t, c := r.Mandate.Mandate, *r.Transaction, *r.Charge
	if r.Confirmation.By != "mandate:"+m.ID {
		return invalid("confirmation.by %q is not mandate:%s", r.Confirmation.By, m.ID)
	}
	if t.Kind != KindCheckout && t.Kind != KindPaymentAPI && t.Kind != KindX402 {
		return invalid("transaction.kind %q is not checkout, payment_api or x402", t.Kind)
	}
	if err := checkText("transaction.source", t.Source, true); err != nil {
		return err
	}
	if t.MerchantOrigin != r.Action.Origin || OriginOf(t.MerchantOrigin) != t.MerchantOrigin {
		return invalid("transaction.merchantOrigin is not the action's origin")
	}
	if t.RequestDigest != r.Action.RequestDigest {
		return invalid("transaction.requestDigest is not the action's")
	}
	if t.OrderID != r.Result.OrderID || r.Result.OrderIDSource == OrderFromText {
		return invalid("transaction.orderId must be the result's, from the response's JSON or Location")
	}
	if s := t.Settlement; s != nil {
		if t.Kind != KindX402 {
			return invalid("only an x402 transaction has a settlement")
		}
		for name, v := range map[string]string{"network": s.Network, "transaction": s.Transaction, "payer": s.Payer} {
			if err := checkText("transaction.settlement."+name, v, name != "payer"); err != nil {
				return err
			}
		}
	}
	if t.Currency != m.Scope.Currency {
		return invalid("transaction.currency %q is not the mandate's %q", t.Currency, m.Scope.Currency)
	}
	amount, err := canonicalAmount("transaction.amount", t.Amount, t.Currency)
	if err != nil {
		return err
	}
	before, err := canonicalAmount("charge.spentBefore", c.SpentBefore, m.Scope.Currency)
	if err != nil {
		return err
	}
	after, err := canonicalAmount("charge.spentAfter", c.SpentAfter, m.Scope.Currency)
	if err != nil {
		return err
	}
	limit, _ := ParseAmount(m.Scope.MaxAmount, m.Scope.Currency)
	at, _ := ParseTime(r.Confirmation.At)
	if why := m.Allows(Bounds{At: at, Kind: t.Kind, Origin: t.MerchantOrigin, Currency: t.Currency, Amount: amount}); why != "" {
		return invalid("the payment is outside the mandate: %s", why)
	}
	if after != before+amount || after > limit {
		return invalid("charge: spentAfter must be spentBefore plus the amount, at most the mandate's maxAmount")
	}
	if c.Use < 1 || c.Use > m.Scope.MaxCount {
		return invalid("charge.use %d is not 1 to the mandate's maxCount %d", c.Use, m.Scope.MaxCount)
	}
	issued, _ := ParseTime(m.IssuedAt)
	if at.Before(issued) {
		return invalid("the payment was approved before the mandate was issued")
	}
	return nil
}
