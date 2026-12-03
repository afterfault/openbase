// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package logins

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
)

// On macOS and Linux a saved login is encrypted with AES-256-GCM under a
// random key made once per machine and kept in the system's secret store
// (the login Keychain, or the desktop keyring through libsecret). Where
// there is no store (a server without a desktop session, CI), the file is
// written as plain JSON, readable only by its owner, and Plain says why.

// aesMagic starts a file protect encrypted; a nonce and the sealed JSON
// follow.
var aesMagic = []byte("OBAESGCM1")

// keyStore keeps the machine's key. get returns errNoKey when none is
// saved.
type keyStore interface {
	get() ([]byte, error)
	set(key []byte) error
}

var errNoKey = errors.New("no key saved")

var (
	keyMu    sync.Mutex
	store    = systemStore()
	key      []byte
	keyErr   error // why there is no key: no store, or the store failed
	keyTried bool
)

// machineKey returns the machine's key, making and saving one the first
// time. The outcome is kept for the life of the process.
func machineKey() ([]byte, error) {
	keyMu.Lock()
	defer keyMu.Unlock()
	if keyTried {
		return key, keyErr
	}
	keyTried = true
	key, keyErr = loadOrMakeKey()
	return key, keyErr
}

func loadOrMakeKey() ([]byte, error) {
	if store == nil {
		return nil, errors.New("this system has no secret store OpenBase can use")
	}
	k, err := store.get()
	if errors.Is(err, errNoKey) {
		k = make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			return nil, err
		}
		if err := store.set(k); err != nil {
			return nil, err
		}
		// Read it back: a store that takes a key but cannot give it back
		// would leave files no one can open.
		if k, err = store.get(); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if len(k) != 32 {
		return nil, errors.New("the key in the secret store is damaged")
	}
	return k, nil
}

// encodeKey and decodeKey write the key as text for the store.
func encodeKey(k []byte) string { return hex.EncodeToString(k) }

func decodeKey(s string) ([]byte, error) {
	k, err := hex.DecodeString(string(bytes.TrimSpace([]byte(s))))
	if err != nil || len(k) != 32 {
		return nil, errors.New("the key in the secret store is damaged")
	}
	return k, nil
}

// Plain says why saved logins are written unencrypted on this machine, or
// "" when they are encrypted.
func Plain() string {
	if _, err := machineKey(); err != nil {
		return "no system keyring is available (" + err.Error() + "), so saved logins are stored as plain JSON readable only by you"
	}
	return ""
}

// protect encrypts b with the machine's key; with no key it leaves b as it
// is.
func protect(b []byte) ([]byte, error) {
	k, err := machineKey()
	if err != nil {
		return b, nil //nolint:nilerr // no secret store: plain, owner-only file (Plain says so)
	}
	aead, err := newAEAD(k)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := append(append([]byte(nil), aesMagic...), nonce...)
	return aead.Seal(out, nonce, b, aesMagic), nil
}

// unprotect reverses protect; a file without the mark is read as it is.
func unprotect(b []byte) ([]byte, error) {
	if !bytes.HasPrefix(b, aesMagic) {
		return b, nil
	}
	k, err := machineKey()
	if err != nil {
		return nil, fmt.Errorf("it is encrypted with a key in the system keyring, which cannot be read now: %w", err)
	}
	aead, err := newAEAD(k)
	if err != nil {
		return nil, err
	}
	b = b[len(aesMagic):]
	if len(b) < aead.NonceSize() {
		return nil, errors.New("it is damaged")
	}
	out, err := aead.Open(nil, b[:aead.NonceSize()], b[aead.NonceSize():], aesMagic)
	if err != nil {
		return nil, errors.New("it cannot be decrypted with this machine's key (it was saved on another machine, or the key was replaced)")
	}
	return out, nil
}

func newAEAD(k []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
