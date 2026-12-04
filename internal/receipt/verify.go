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
	"strings"
	"time"
)

// ErrInvalid is wrapped by every error Verify returns for a receipt that
// does not check out.
var ErrInvalid = errors.New("receipt is not valid")

var (
	receiptIDPattern = regexp.MustCompile(`^rcp_[0-9a-f]{32}$`)
	actionIDPattern  = regexp.MustCompile(`^act_[0-9a-f]{12}$`)
	digestPattern    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	keyIDPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	methodPattern    = regexp.MustCompile(`^[A-Z]{1,16}$`)
)

// Field limits.
const (
	maxText = 512
	maxURL  = 2048
)

// Key is one verification key: the public key and the window it is valid
// in (zero times mean unbounded).
type Key struct {
	Public    ed25519.PublicKey
	NotBefore time.Time
	Expires   time.Time
}

// KeySet maps key IDs (RFC 7638 thumbprints) to keys.
type KeySet map[string]Key

// Verified says what Verify checked: the receipt, the key that signed it and the key that sealed its choice.
type Verified struct {
	Receipt  Receipt
	KeyID    string
	ChoiceBy string
	// MandateBy is the key ID of the person who signed the receipt's
	// mandate ("" for a receipt without one). Verify checks the mandate's
	// signature with the key the mandate carries; whether that key is the
	// person's is for the verifier to check against a key it trusts.
	MandateBy string
}

// Decode reads a receipt file strictly: it must be canonicalisable (see
// Parse), hold nothing but the envelope's fields, and every receipt field
// must be known, so a field added by tampering cannot ride along unsigned
// or be dropped on re-encoding.
func Decode(data []byte) (Envelope, error) {
	if _, err := Parse(data); err != nil {
		return Envelope{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var e Envelope
	if err := d.Decode(&e); err != nil {
		return Envelope{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	// Re-encoding must give back exactly the signed tree: a member the
	// struct drops (an empty optional the file spelled out, a null) would
	// otherwise be outside the signature.
	want, err := Parse(data)
	if err != nil {
		return Envelope{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	wantBytes, err := Canonical(want)
	if err != nil {
		return Envelope{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	got, err := CanonicalOf(e)
	if err != nil {
		return Envelope{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if !bytes.Equal(got, wantBytes) {
		return Envelope{}, fmt.Errorf("%w: the file holds members a receipt does not have, or empty optional ones", ErrInvalid)
	}
	return e, nil
}

// Verify checks a receipt file against a key set: the strict decoding,
// every field's form, the order of the times, the choice record's
// signature and link to the receipt, and the receipt's signature, by a key
// in the set that was valid when the receipt was issued.
func Verify(data []byte, keys KeySet) (Verified, error) {
	e, err := Decode(data)
	if err != nil {
		return Verified{}, err
	}
	return VerifyEnvelope(e, keys)
}

// VerifyEnvelope is Verify for an envelope already decoded.
func VerifyEnvelope(e Envelope, keys KeySet) (Verified, error) {
	r := e.Receipt
	if err := check(r); err != nil {
		return Verified{}, err
	}
	issued, _ := ParseTime(r.IssuedAt)
	sealed, _ := ParseTime(r.Choice.Record.SealedAt)
	if e.Signature.KeyID != r.Agent.KeyID {
		return Verified{}, fmt.Errorf("%w: signature key %q is not the receipt's agent key %q", ErrInvalid, e.Signature.KeyID, r.Agent.KeyID)
	}
	if err := verifySig(keys, e.Signature, receiptContext, r, issued); err != nil {
		return Verified{}, fmt.Errorf("%w: receipt signature: %w", ErrInvalid, err)
	}
	c := r.Choice
	if c.Signature.KeyID != c.Record.Agent.KeyID {
		return Verified{}, fmt.Errorf("%w: choice signature key is not the choice record's agent key", ErrInvalid)
	}
	if err := verifySig(keys, c.Signature, choiceContext, c.Record, sealed); err != nil {
		return Verified{}, fmt.Errorf("%w: choice signature: %w", ErrInvalid, err)
	}
	v := Verified{Receipt: r, KeyID: e.Signature.KeyID, ChoiceBy: c.Signature.KeyID}
	if r.Mandate != nil {
		v.MandateBy = r.Mandate.Signature.KeyID
	}
	return v, nil
}

func verifySig(keys KeySet, s Signature, context string, v any, at time.Time) error {
	if s.Alg != Alg {
		return fmt.Errorf("algorithm %q is not %s", s.Alg, Alg)
	}
	k, ok := keys[s.KeyID]
	if !ok {
		return fmt.Errorf("key %q is not in the key set", s.KeyID)
	}
	if len(k.Public) != ed25519.PublicKeySize || Thumbprint(k.Public) != s.KeyID {
		return fmt.Errorf("key %q does not match its thumbprint", s.KeyID)
	}
	if !k.NotBefore.IsZero() && at.Before(k.NotBefore) {
		return fmt.Errorf("key %q was not yet valid at %s", s.KeyID, FormatTime(at))
	}
	if !k.Expires.IsZero() && !at.Before(k.Expires) {
		return fmt.Errorf("key %q had expired at %s", s.KeyID, FormatTime(at))
	}
	sig, err := base64.RawURLEncoding.Strict().DecodeString(s.Sig)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("signature is not a base64url Ed25519 signature")
	}
	body, err := CanonicalOf(v)
	if err != nil {
		return err
	}
	if !ed25519.Verify(k.Public, append([]byte(context), body...), sig) {
		return errors.New("signature does not match")
	}
	return nil
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// check validates everything but the signatures.
func check(r Receipt) error {
	switch r.Version {
	case Version:
		if r.Mandate != nil || r.Charge != nil || r.Transaction != nil {
			return invalid("a %s receipt has no mandate, charge or transaction", Version)
		}
	case VersionMandate:
		if err := checkMandateReceipt(r); err != nil {
			return err
		}
	default:
		return invalid("version %q is not %s or %s", r.Version, Version, VersionMandate)
	}
	if !receiptIDPattern.MatchString(r.ID) {
		return invalid("id %q is not rcp_ and 32 hex digits", r.ID)
	}
	if err := checkAgent("agent", r.Agent); err != nil {
		return err
	}
	if err := checkText("session", r.Session, true); err != nil {
		return err
	}
	if !actionIDPattern.MatchString(r.ActionID) {
		return invalid("actionId %q is not act_ and 12 hex digits", r.ActionID)
	}
	times := map[string]string{
		"issuedAt": r.IssuedAt, "confirmation.at": r.Confirmation.At,
		"action.heldAt": r.Action.HeldAt, "result.completedAt": r.Result.CompletedAt,
		"choice.record.sealedAt": r.Choice.Record.SealedAt,
	}
	parsed := map[string]time.Time{}
	for name, s := range times {
		t, err := ParseTime(s)
		if err != nil {
			return invalid("%s: %v", name, err)
		}
		parsed[name] = t
	}
	order := []string{"action.heldAt", "choice.record.sealedAt", "confirmation.at", "result.completedAt", "issuedAt"}
	for i := 1; i < len(order); i++ {
		if parsed[order[i]].Before(parsed[order[i-1]]) {
			return invalid("%s is before %s", order[i], order[i-1])
		}
	}
	if err := checkText("confirmation.by", r.Confirmation.By, true); err != nil {
		return err
	}
	if err := checkText("confirmation.shown.summary", r.Confirmation.Shown.Summary, false); err != nil {
		return err
	}
	if !digestPattern.MatchString(r.Confirmation.Shown.Digest) {
		return invalid("confirmation.shown.digest is not sha256: and 64 hex digits")
	}
	if !methodPattern.MatchString(r.Action.Method) {
		return invalid("action.method %q is not an HTTP method", r.Action.Method)
	}
	if err := checkOrigin("action.origin", r.Action.Origin); err != nil {
		return err
	}
	if !digestPattern.MatchString(r.Action.RequestDigest) {
		return invalid("action.requestDigest is not sha256: and 64 hex digits")
	}
	if r.Result.Status < 100 || r.Result.Status > 599 {
		return invalid("result.status %d is not an HTTP status", r.Result.Status)
	}
	if r.Result.OrderID != "" && !orderID(r.Result.OrderID) {
		return invalid("result.orderId is not 1 to 64 letters, digits, - or _ with a digit")
	}
	switch r.Result.OrderIDSource {
	case "":
		if r.Result.OrderID != "" {
			return invalid("result.orderId has no orderIdSource")
		}
	case OrderFromJSON, OrderFromLocation, OrderFromText:
		if r.Result.OrderID == "" {
			return invalid("result.orderIdSource without an orderId")
		}
	default:
		return invalid("result.orderIdSource %q is not json, location or text", r.Result.OrderIDSource)
	}
	if r.Proof.Before != "" && !digestPattern.MatchString(r.Proof.Before) {
		return invalid("proof.before is not sha256: and 64 hex digits")
	}
	if !digestPattern.MatchString(r.Proof.After) {
		return invalid("proof.after is not sha256: and 64 hex digits")
	}
	return checkChoice(r)
}

func checkChoice(r Receipt) error {
	c := r.Choice.Record
	if c.Version != ChoiceVersion {
		return invalid("choice.record.version %q is not %s", c.Version, ChoiceVersion)
	}
	if c.Session != r.Session || c.ActionID != r.ActionID {
		return invalid("choice record is for another session or action")
	}
	if c.Source != SourceAgent && c.Source != SourcePage {
		return invalid("choice.record.source %q is not agent or page", c.Source)
	}
	if err := checkText("choice.record.product", c.Product, false); err != nil {
		return err
	}
	if err := checkText("choice.record.store", c.Store, true); err != nil {
		return err
	}
	if c.URL != "" {
		if err := checkURL("choice.record.url", c.URL); err != nil {
			return err
		}
	}
	if err := checkAgent("choice.record.agent", c.Agent); err != nil {
		return err
	}
	if c.Agent.SignatureAgent != r.Agent.SignatureAgent {
		return invalid("choice record names another Signature-Agent")
	}
	return nil
}

func checkAgent(name string, a Agent) error {
	if !keyIDPattern.MatchString(a.KeyID) {
		return invalid("%s.keyid is not an RFC 7638 thumbprint", name)
	}
	if err := checkURL(name+".signatureAgent", a.SignatureAgent); err != nil {
		return err
	}
	return nil
}

func checkText(name, s string, required bool) error {
	if required && s == "" {
		return invalid("%s is empty", name)
	}
	if len(s) > maxText || Text(s, maxText) != s {
		return invalid("%s is longer than %d bytes or holds control characters", name, maxText)
	}
	return nil
}

func checkURL(name, s string) error {
	if len(s) > maxURL || Text(s, maxURL) != s {
		return invalid("%s is too long or holds control characters", name)
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return invalid("%s %q is not an http(s) URL", name, s)
	}
	return nil
}

func checkOrigin(name, s string) error {
	if err := checkURL(name, s); err != nil {
		return err
	}
	u, _ := url.Parse(s)
	if u.Scheme+"://"+strings.ToLower(u.Host) != s {
		return invalid("%s %q is not a lower-case scheme://host[:port] origin", name, s)
	}
	return nil
}
