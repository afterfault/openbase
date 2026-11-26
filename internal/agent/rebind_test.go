// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

// A restored agent answers to its source's token until the control plane
// rebinds it; after that only the fork's token works, so a replayed rebind
// with the old token cannot take the agent over.
func TestRebindAuth(t *testing.T) {
	a := &api{id: "src", auth: sha256.Sum256([]byte("Bearer src-token"))}
	srv := httptest.NewServer(a)
	defer srv.Close()
	post := func(tok, body string) int {
		req, err := http.NewRequest(http.MethodPost, srv.URL+contract.AgentPathRebind, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	hijack := `{"sessionId":"victim","token":"attacker"}`
	if c := post("", hijack); c != http.StatusUnauthorized {
		t.Errorf("no token: %d", c)
	}
	if c := post("wrong", hijack); c != http.StatusUnauthorized {
		t.Errorf("wrong token: %d", c)
	}
	if c := post("src-token", `{"sessionId":"fork-1","token":"fork-token"}`); c != http.StatusOK {
		t.Fatalf("control-plane rebind: %d", c)
	}
	if c := post("src-token", hijack); c != http.StatusUnauthorized {
		t.Errorf("source token after the rebind: %d", c)
	}
	if c := post("fork-token", `{"sessionId":"x","token":"a\r\nb"}`); c != http.StatusBadRequest {
		t.Errorf("token with CRLF: %d", c)
	}
	if id, _ := a.identity(); id != "fork-1" {
		t.Errorf("identity %s, want fork-1", id)
	}
}
