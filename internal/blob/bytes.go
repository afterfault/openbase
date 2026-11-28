// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package blob

import (
	"bytes"
	"io"
)

// SealBytes encrypts a small value with a key from DeriveKey.
func SealBytes(key, plain []byte) ([]byte, error) {
	r, err := Seal(key, bytes.NewReader(plain))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// OpenBytes decrypts a value sealed by SealBytes.
func OpenBytes(key, sealed []byte) ([]byte, error) {
	r, err := Open(key, bytes.NewReader(sealed))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}
