// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"strings"
	"testing"
)

// A plain-text address that leaves the machine is named; loopback and TLS
// addresses are not.
func TestPlainTextWarnings(t *testing.T) {
	for _, tc := range []struct {
		public, connect string
		want            []string
	}{
		{"http://127.0.0.1:8080", "ws://127.0.0.1:8080", nil},
		{"http://localhost:8080", "ws://[::1]:8080", nil},
		{"https://ob.example.com", "wss://ob.example.com", nil},
		{"http://10.0.0.5:8080", "ws://10.0.0.5:8080", []string{"OPENBASE_PUBLIC_URL", "OPENBASE_CONNECT_URL"}},
		{"https://ob.example.com", "ws://cdp.example.com", []string{"OPENBASE_CONNECT_URL"}},
	} {
		got := Config{PublicURL: tc.public, ConnectURL: tc.connect}.PlainTextWarnings()
		if len(got) != len(tc.want) {
			t.Fatalf("%s %s: %q", tc.public, tc.connect, got)
		}
		for i, w := range tc.want {
			if !strings.HasPrefix(got[i], w+" is ") {
				t.Fatalf("%s %s: %q", tc.public, tc.connect, got)
			}
		}
	}
}
