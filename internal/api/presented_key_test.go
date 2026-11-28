// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http/httptest"
	"testing"
)

func TestPresentedKey(t *testing.T) {
	for name, tc := range map[string]struct{ header, value, want string }{
		"bearer":       {"Authorization", "Bearer ob_k1", "ob_k1"},
		"lower-case":   {"Authorization", "bearer ob_k1", "ob_k1"},
		"upper-case":   {"Authorization", "BEARER ob_k1", "ob_k1"},
		"basic":        {"Authorization", "Basic b2I6aw==", ""},
		"x-bb-api-key": {"X-BB-API-Key", "ob_k2", "ob_k2"},
		"no scheme":    {"Authorization", "ob_k1", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.Header.Set(tc.header, tc.value)
			if got := PresentedKey(r); got != tc.want {
				t.Fatalf("PresentedKey = %q, want %q", got, tc.want)
			}
		})
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-BB-API-Key", "ob_header")
	r.Header.Set("Authorization", "Bearer ob_bearer")
	if got := PresentedKey(r); got != "ob_header" {
		t.Fatalf("X-BB-API-Key comes first, as in Authenticate: got %q", got)
	}
}
