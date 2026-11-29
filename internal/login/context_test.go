// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package login

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A server that refuses this machine's zone does not stop openbase login:
// the context is created without one.
func TestCreateContextDropsRefusedZone(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		if _, ok := b["timezone"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"message":"timezone must be an IANA zone such as Europe/Berlin"}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"ctx_1"}`))
	}))
	defer srv.Close()
	t.Setenv("TZ", "EST5EDT")
	c := &Client{Base: srv.URL, Key: "k", HTTP: srv.Client()}
	id, err := c.CreateContext(t.Context(), "app.example.com")
	if err != nil || id != "ctx_1" {
		t.Fatalf("CreateContext: %q, %v", id, err)
	}
	if len(bodies) != 2 || bodies[0]["timezone"] != "EST5EDT" || bodies[1]["personal"] != true {
		t.Fatalf("requests: %v", bodies)
	}
	if _, ok := bodies[1]["timezone"]; ok {
		t.Fatalf("the retry sent the refused zone: %v", bodies[1])
	}
}
