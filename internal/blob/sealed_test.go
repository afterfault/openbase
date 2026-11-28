// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package blob

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"testing"
)

func roundTrip(t *testing.T, key, plain []byte) []byte {
	t.Helper()
	r, err := Seal(key, bytes.NewReader(plain))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

func TestSealedRoundTrip(t *testing.T) {
	key, _ := DeriveKey("0123456789abcdef0123456789abcdef", "contexts")
	for _, size := range []int{0, 1, sealRecord - 1, sealRecord, sealRecord + 1, 3*sealRecord + 7} {
		plain := make([]byte, size)
		_, _ = rand.Read(plain)
		sealed := roundTrip(t, key, plain)
		r, err := Open(key, bytes.NewReader(sealed))
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("size %d: round trip failed: %v", size, err)
		}
	}
}

func TestSealedRejectsTampering(t *testing.T) {
	key, _ := DeriveKey("0123456789abcdef0123456789abcdef", "contexts")
	other, _ := DeriveKey("0123456789abcdef0123456789abcdef", "downloads")
	plain := make([]byte, 2*sealRecord+10)
	sealed := roundTrip(t, key, plain)
	cases := map[string]func() ([]byte, []byte){
		"wrong key":           func() ([]byte, []byte) { return other, sealed },
		"truncated":           func() ([]byte, []byte) { return key, sealed[:len(sealed)-30] },
		"dropped final":       func() ([]byte, []byte) { return key, sealed[:12+4+sealRecord+16] },
		"flipped bit":         func() ([]byte, []byte) { c := bytes.Clone(sealed); c[40] ^= 1; return key, c },
		"trailing bytes":      func() ([]byte, []byte) { return key, append(bytes.Clone(sealed), 0) },
		"not a sealed stream": func() ([]byte, []byte) { return key, []byte("plain text") },
	}
	for name, tc := range cases {
		k, data := tc()
		r, err := Open(k, bytes.NewReader(data))
		if err == nil {
			_, err = io.ReadAll(r)
		}
		if !errors.Is(err, ErrSealed) {
			t.Fatalf("%s: got %v, want ErrSealed", name, err)
		}
	}
}
