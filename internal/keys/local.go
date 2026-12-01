// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package keys

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/afterfault/openbase/internal/blob"
)

// LocalProvider wraps data keys with a key derived from OPENBASE_SECRET_KEY.
// Whoever holds that secret (the operator) can unwrap them.
type LocalProvider struct {
	aead cipher.AEAD
	id   string
	err  error
}

// errLocal means the local key-encryption key does not open a wrapped key:
// it was wrapped under another OPENBASE_SECRET_KEY, or altered.
var errLocal = errors.New("the data key was not wrapped by this installation's OPENBASE_SECRET_KEY, or was altered")

// NewLocal derives the local key-encryption key from the installation secret.
func NewLocal(secret string) *LocalProvider {
	p := &LocalProvider{}
	key, err := blob.DeriveKey(secret, "project key encryption v1")
	if err == nil {
		var block cipher.Block
		if block, err = aes.NewCipher(key); err == nil {
			p.aead, err = cipher.NewGCM(block)
		}
	}
	p.err = err
	// The identity is a digest of the key, so it names it without revealing it.
	d := sha256.Sum256(append([]byte("openbase local kek id "), key...))
	p.id = "local:" + hex.EncodeToString(d[:8])
	return p
}

// ID names the local key by a digest of it.
func (p *LocalProvider) ID() string { return p.id }

// Wrap seals plaintext with AES-256-GCM: nonce | ciphertext.
func (p *LocalProvider) Wrap(_ context.Context, plaintext, aad []byte) ([]byte, error) {
	if p.err != nil {
		return nil, p.err
	}
	n := make([]byte, p.aead.NonceSize())
	if _, err := rand.Read(n); err != nil {
		return nil, err
	}
	return p.aead.Seal(n, n, plaintext, aad), nil
}

// Unwrap opens what Wrap returned for the same aad.
func (p *LocalProvider) Unwrap(_ context.Context, wrapped, aad []byte) ([]byte, error) {
	if p.err != nil {
		return nil, p.err
	}
	ns := p.aead.NonceSize()
	if len(wrapped) < ns+p.aead.Overhead() {
		return nil, errLocal
	}
	plain, err := p.aead.Open(nil, wrapped[:ns], wrapped[ns:], aad)
	if err != nil {
		return nil, errLocal
	}
	return plain, nil
}
