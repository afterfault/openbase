// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

// The control plane starts a home exit session only on an agent that says it
// carries the exit; an older one does not, and is refused.
func TestAgentAdvertisesCapabilities(t *testing.T) {
	a := &api{auth: sha256.Sum256([]byte("Bearer tok")), started: make(chan struct{})}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, healthRequest(""))
	if !contract.HasCapability(w.Header(), contract.AgentCapabilityExit) {
		t.Fatalf("health headers %v", w.Header())
	}
	r := httptest.NewRequest(http.MethodGet, contract.AgentPathHealth, nil)
	r.Header.Set("Authorization", "Bearer nope")
	w = httptest.NewRecorder()
	a.ServeHTTP(w, r)
	if w.Header().Get(contract.AgentCapabilitiesHeader) != "" {
		t.Fatal("an unauthenticated caller learned the capabilities")
	}
}
