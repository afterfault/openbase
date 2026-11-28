// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestPublicRoutesMount fails if two patterns conflict (ServeMux panics) and
// checks the hand-dispatched function paths reach their handlers.
func TestPublicRoutesMount(t *testing.T) {
	a := &API{}
	h := a.Public()
	if h == nil {
		t.Fatal("no handler")
	}
	for _, c := range [][2]string{{"GET", "/v1/functions/builds/x"}, {"GET", "/v1/functions/versions/x/invocations"}, {"GET", "/v1/functions/x/versions"},
		{"GET", "/v1/secrets/keypair"}, {"POST", "/v1/webhooks/x/secret"}, {"POST", "/v1/fetch"}, {"POST", "/v1/search"}, {"POST", "/v1/functions/builds"},
		{"GET", "/v1/x/contexts"}, {"POST", "/v1/x/sessions/x/handoffs"}, {"GET", "/v1/x/handoffs/x"}} {
		path := c[1]
		req := httptest.NewRequest(c[0], path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: status %d, want 401 (routed to a secured handler)", c[0], path, rec.Code)
		}
	}
}
