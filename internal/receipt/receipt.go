// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package receipt is the OpenBase receipt, version 0 (docs/receipts.md): a
// signed, offline-verifiable record of one consequential action a person
// confirmed in a session, with the order ID the response showed and the
// agent's sealed choice record. It signs with the project's Web Bot Auth
// Ed25519 key and checks against the same key directory.
//
// The package uses the standard library only and nothing else in this
// repository, so the verifier can be copied out on its own.
package receipt

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"time"
)

// Versions and the signature contexts. A signature covers its context
// string followed by the canonical JSON of the signed object, so a
// receipt signature can never be read as a choice signature, or as a Web
// Bot Auth HTTP message signature made with the same key (whose signature
// base starts with a quoted component name).
const (
	Version        = "openbase.receipt/v0"
	ChoiceVersion  = "openbase.choice/v0"
	receiptContext = "openbase-receipt-v0\n"
	choiceContext  = "openbase-choice-v0\n"
	requestContext = "openbase-request-v0\n"
	respContext    = "openbase-response-v0\n"
	// Alg is the only signature algorithm of v0.
	Alg = "ed25519"
	// TimeFormat is how every time in a receipt is written: UTC, with
	// milliseconds, so the canonical form of a time is unique.
	TimeFormat = "2006-01-02T15:04:05.000Z"
	// SaltBytes is the length of a request digest's salt.
	SaltBytes = 32
)

// Envelope is a receipt file: the receipt and its detached signature.
type Envelope struct {
	Receipt   Receipt   `json:"receipt"`
	Signature Signature `json:"signature"`
}

// Signature is a detached Ed25519 signature. KeyID is the key's RFC 7638
// JWK thumbprint, as in the Web Bot Auth key directory; Sig is base64url
// without padding.
type Signature struct {
	Alg   string `json:"alg"`
	KeyID string `json:"keyid"`
	Sig   string `json:"sig"`
}

// Receipt is the signed body.
type Receipt struct {
	Version      string       `json:"version"`
	ID           string       `json:"id"`
	IssuedAt     string       `json:"issuedAt"`
	Agent        Agent        `json:"agent"`
	Session      string       `json:"session"`
	ActionID     string       `json:"actionId"`
	Confirmation Confirmation `json:"confirmation"`
	Action       Action       `json:"action"`
	Result       Result       `json:"result"`
	Choice       SealedChoice `json:"choice"`
	Proof        Proof        `json:"proof"`
	// Mandate, Charge and Transaction are in a payment approved by a
	// mandate (version VersionMandate, docs/mandates.md) and only there.
	Mandate     *MandateEnvelope `json:"mandate,omitempty"`
	Charge      *Charge          `json:"charge,omitempty"`
	Transaction *Transaction     `json:"transaction,omitempty"`
}

// Agent is who signed: the key and the Signature-Agent URL whose key
// directory publishes it (docs/web-bot-auth.md).
type Agent struct {
	KeyID          string `json:"keyid"`
	SignatureAgent string `json:"signatureAgent"`
}

// Confirmation is the person's approval of the held request: who approved
// it, when, and a digest of the record they were shown.
type Confirmation struct {
	By    string `json:"by"`
	At    string `json:"at"`
	Shown Shown  `json:"shown"`
}

// Shown is what the approver saw: the one-line summary, and the digest of
// the canonical JSON of the held record's shown fields.
type Shown struct {
	Summary string `json:"summary"`
	Digest  string `json:"digest"`
}

// Action is the request that was held and then sent.
type Action struct {
	Method        string `json:"method"`
	Origin        string `json:"origin"`
	RequestDigest string `json:"requestDigest"`
	HeldAt        string `json:"heldAt"`
}

// Result is what the site answered.
type Result struct {
	Status        int    `json:"status"`
	CompletedAt   string `json:"completedAt"`
	OrderID       string `json:"orderId,omitempty"`
	OrderIDSource string `json:"orderIdSource,omitempty"`
}

// SealedChoice is a choice record with its own signature, made when the
// choice was sealed, before the request was released.
type SealedChoice struct {
	Record    ChoiceRecord `json:"record"`
	Signature Signature    `json:"signature"`
}

// ChoiceRecord is what the agent picked: the product and the store. Source
// is "agent" when the agent supplied it, or "page" when it was taken from
// the held request's page at confirmation.
type ChoiceRecord struct {
	Version  string `json:"version"`
	Session  string `json:"session"`
	ActionID string `json:"actionId"`
	SealedAt string `json:"sealedAt"`
	Source   string `json:"source"`
	Product  string `json:"product,omitempty"`
	Store    string `json:"store"`
	URL      string `json:"url,omitempty"`
	Agent    Agent  `json:"agent"`
}

// Proof links the receipt to the evidence: Before is the digest of the
// screenshot taken when the request was held (absent without one), After
// the digest of the response (ResponseDigest).
type Proof struct {
	Before string `json:"before,omitempty"`
	After  string `json:"after"`
}

// Choice sources.
const (
	SourceAgent = "agent"
	SourcePage  = "page"
)

// FormatTime writes t as TimeFormat.
func FormatTime(t time.Time) string { return t.UTC().Format(TimeFormat) }

// ParseTime reads a time written as TimeFormat, and nothing else.
func ParseTime(s string) (time.Time, error) {
	t, err := time.Parse(TimeFormat, s)
	if err != nil || FormatTime(t) != s {
		return time.Time{}, errors.New("time must be written as " + TimeFormat)
	}
	return t, nil
}

// Digest is "sha256:" and the lower-case hex SHA-256 of b.
func Digest(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// DigestOf is the Digest of the canonical JSON of v.
func DigestOf(v any) (string, error) {
	b, err := CanonicalOf(v)
	if err != nil {
		return "", err
	}
	return Digest(b), nil
}

// RequestDigest commits to one request: the SHA-256 of the context, a
// random 32-byte salt, the method, the URL and the body (method and URL
// each followed by a zero byte). The salt keeps a receipt holder from
// guessing low-entropy fields (a card number) from the digest; it stays
// with the operator, who can open the commitment to a party that holds the
// request.
func RequestDigest(salt []byte, method, url string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(requestContext))
	h.Write(salt)
	h.Write([]byte(method))
	h.Write([]byte{0})
	h.Write([]byte(url))
	h.Write([]byte{0})
	h.Write(body)
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// ResponseDigest digests one response: the context, the decimal status,
// the Location header and the body (status and location each followed by
// a zero byte).
func ResponseDigest(status int, location string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(respContext))
	h.Write([]byte(strconv.Itoa(status)))
	h.Write([]byte{0})
	h.Write([]byte(location))
	h.Write([]byte{0})
	h.Write(body)
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// Thumbprint is the base64url SHA-256 RFC 7638 thumbprint of an Ed25519
// public key, the key ID Web Bot Auth uses.
func Thumbprint(pub ed25519.PublicKey) string {
	x := base64.RawURLEncoding.EncodeToString(pub)
	sum := sha256.Sum256([]byte(`{"crv":"Ed25519","kty":"OKP","x":"` + x + `"}`))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func sign(priv ed25519.PrivateKey, context string, v any) (Signature, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return Signature{}, errors.New("receipt signing key must be an Ed25519 private key")
	}
	body, err := CanonicalOf(v)
	if err != nil {
		return Signature{}, err
	}
	msg := append([]byte(context), body...)
	return Signature{Alg: Alg, KeyID: Thumbprint(priv.Public().(ed25519.PublicKey)), Sig: base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, msg))}, nil
}

// SealChoice signs a choice record. The record's agent key ID is set to the
// signing key's.
func SealChoice(priv ed25519.PrivateKey, c ChoiceRecord) (SealedChoice, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return SealedChoice{}, errors.New("receipt signing key must be an Ed25519 private key")
	}
	c.Version = ChoiceVersion
	c.Agent.KeyID = Thumbprint(priv.Public().(ed25519.PublicKey))
	sig, err := sign(priv, choiceContext, c)
	return SealedChoice{Record: c, Signature: sig}, err
}

// Sign signs a receipt, after checking it the way Verify will (signatures
// aside), so an issuer never hands out a receipt verifiers refuse. The
// receipt's agent key ID is set to the signing key's, and its version is
// VersionMandate when it records a mandate, else Version.
func Sign(priv ed25519.PrivateKey, r Receipt) (Envelope, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return Envelope{}, errors.New("receipt signing key must be an Ed25519 private key")
	}
	r.Version = Version
	if r.Mandate != nil {
		r.Version = VersionMandate
	}
	r.Agent.KeyID = Thumbprint(priv.Public().(ed25519.PublicKey))
	if err := check(r); err != nil {
		return Envelope{}, err
	}
	sig, err := sign(priv, receiptContext, r)
	return Envelope{Receipt: r, Signature: sig}, err
}
