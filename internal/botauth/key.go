// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package botauth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
)

// Media type and well-known path of a key directory, and the tags that
// mark Web Bot Auth request and directory signatures.
const (
	MediaType     = "application/http-message-signatures-directory+json"
	WellKnownPath = "/.well-known/http-message-signatures-directory"
	Tag           = "web-bot-auth"
	DirectoryTag  = "http-message-signatures-directory"
	// NonceBytes is the nonce length verifiers expect (64 random bytes).
	NonceBytes = 64
)

// JWK is an Ed25519 public key as a directory lists it. Kid is the key's
// RFC 8037 thumbprint, the keyid its signatures carry. Nbf and Exp, when set,
// are the Unix times the key starts and stops being used.
type JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	Kid string `json:"kid"`
	X   string `json:"x"`
	Use string `json:"use"`
	Nbf int64  `json:"nbf,omitempty"`
	Exp int64  `json:"exp,omitempty"`
}

// Thumbprint is the base64url SHA-256 JWK thumbprint of an Ed25519 public
// key (RFC 7638 with the OKP members of RFC 8037 appendix A.3).
func Thumbprint(pub ed25519.PublicKey) string {
	x := base64.RawURLEncoding.EncodeToString(pub)
	sum := sha256.Sum256([]byte(`{"crv":"Ed25519","kty":"OKP","x":"` + x + `"}`))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// PublicJWK returns the public half of a key as a JWK.
func PublicJWK(pub ed25519.PublicKey) JWK {
	return JWK{Kty: "OKP", Crv: "Ed25519", Kid: Thumbprint(pub), X: base64.RawURLEncoding.EncodeToString(pub), Use: "sig"}
}

// GenerateKey makes a new Ed25519 signing key and returns it with its
// thumbprint.
func GenerateKey() (ed25519.PrivateKey, string, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, "", err
	}
	return priv, Thumbprint(pub), nil
}

// KeyFromSeed rebuilds a private key from its 32-byte seed and checks it
// against the thumbprint it was stored under.
func KeyFromSeed(seed []byte, keyID string) (ed25519.PrivateKey, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("bot auth key seed must be 32 bytes")
	}
	priv := ed25519.NewKeyFromSeed(seed)
	if keyID != "" && Thumbprint(priv.Public().(ed25519.PublicKey)) != keyID {
		return nil, errors.New("bot auth key does not match its key ID")
	}
	return priv, nil
}
