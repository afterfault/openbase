// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package secret holds values that must never reach output: API keys,
// signing keys, passwords from the environment. Reviews kept finding keys in
// --dry-run output, backups, logs and error messages (bug class 4), each time
// through a different printer. A Value prints the same fixed text through
// every one of them (fmt verbs, String, JSON, text marshalling, slog), so a
// key that ends up in a log line, an error or an API response by accident
// shows as "[redacted]". The real value comes out only through Reveal, which
// is easy to find in review.
package secret

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
)

// Redacted is what a Value prints instead of its contents.
const Redacted = "[redacted]"

// Value is a secret of type T. The zero Value holds the zero T.
//
// The value lives inside a closure. fmt prints a struct's unexported fields
// by reflection, without calling their methods, and with a verb such as %s
// it follows pointers into them; a func is the one kind it never looks
// inside, so even then it prints an address, not the value.
type Value[T any] struct{ get func() T }

// Secret is a secret string, such as an API key.
type Secret = Value[string]

// New wraps v.
func New[T any](v T) Value[T] { return Value[T]{get: func() T { return v }} }

// Reveal returns the secret itself. Call it only where the value has to
// leave the process: an HTTP header, a file written 0600, a child's
// environment, a signature.
func (s Value[T]) Reveal() T {
	if s.get == nil {
		var zero T
		return zero
	}
	return s.get()
}

// IsZero reports whether s holds the zero value (an empty key).
func (s Value[T]) IsZero() bool {
	if s.get == nil {
		return true
	}
	switch v := any(s.get()).(type) {
	case string:
		return v == ""
	case []byte:
		return len(v) == 0
	}
	return false
}

// String returns Redacted.
func (s Value[T]) String() string { return Redacted }

// GoString returns Redacted, for %#v.
func (s Value[T]) GoString() string { return Redacted }

// Format prints Redacted for every verb and flag (%v, %+v, %#v, %s, %q,
// %x, %d and the rest).
func (s Value[T]) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(Redacted)) }

// LogValue makes slog print Redacted.
func (s Value[T]) LogValue() slog.Value { return slog.StringValue(Redacted) }

// MarshalJSON returns the JSON string Redacted.
func (s Value[T]) MarshalJSON() ([]byte, error) { return json.Marshal(Redacted) }

// MarshalText returns Redacted.
func (s Value[T]) MarshalText() ([]byte, error) { return []byte(Redacted), nil }

// UnmarshalJSON reads a secret: reading one in (a credentials file) is
// safe, and the value then prints redacted like any other.
func (s *Value[T]) UnmarshalJSON(b []byte) error {
	var v T
	if bytes.Equal(b, []byte("null")) {
		*s = Value[T]{}
		return nil
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*s = New(v)
	return nil
}

// Equal reports whether a and b hold the same string, in constant time.
func Equal(a, b Secret) bool {
	return subtle.ConstantTimeCompare([]byte(a.Reveal()), []byte(b.Reveal())) == 1
}
