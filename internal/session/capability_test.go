// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
)

// Version skew: an agent from before home exits answers its health check
// but does not carry the exit. A session that chose an exit must not start
// on it, and the refusal says why.
func TestExitSessionNeedsAgentCapability(t *testing.T) {
	s, _ := checkpointService(&fakeCheckpointer{})
	token := s.signer.AgentToken("s1")
	agent := func(caps string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+token {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if caps != "" {
				w.Header().Set(contract.AgentCapabilitiesHeader, caps)
			}
		}))
	}
	needs := []string{contract.AgentCapabilityExit}
	for caps, missing := range map[string]string{"": "exit", "seal": "exit", "exit": "", "seal,exit": ""} {
		srv := agent(caps)
		h, err := s.agentGet(t.Context(), "s1", srv.URL, contract.AgentPathHealth, nil)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got := missingCapability(h, needs); got != missing {
			t.Errorf("agent with %q: missing %q, want %q", caps, got, missing)
		}
		// A session without an exit starts on any agent.
		if got := missingCapability(h, nil); got != "" {
			t.Errorf("no needs: %q", got)
		}
	}
	if msg := capabilityRefusal(contract.AgentCapabilityExit); !strings.Contains(msg, "home exits") || !strings.Contains(msg, "update the session image") {
		t.Fatal(msg)
	}
}

// A checkpoint of a home exit session is refused, with the way that keeps
// the exit: a fork restored from a checkpoint is rebound to new settings
// after the restore, and nothing would keep it on the source's exit.
func TestCheckpointRefusesExitSessions(t *testing.T) {
	s, db := checkpointService(&fakeCheckpointer{})
	s.cfg.SecretKey = testSecret
	for id, e := range map[string]*contract.Egress{
		"exit":  {Exit: "home"},
		"proxy": {Routes: []contract.ProxyRoute{{Server: "http://proxy.test:8080"}}},
	} {
		runningSession(s, db, id)
		r := db.sessions[id]
		r.Egress = seal(t, e)
		db.sessions[id] = r
		_, err := s.Checkpoint(t.Context(), "p1", id)
		if !errors.Is(err, runtime.ErrUnsupported) {
			t.Fatalf("%s: %v", id, err)
		}
		if exit := strings.Contains(err.Error(), "home exit") && strings.Contains(err.Error(), "live fork"); exit != (id == "exit") {
			t.Errorf("%s: %v", id, err)
		}
	}
}

// BugReportOldImageMinimum: an agent from before project minimums drops
// SafeActions.Minimum, so a session's own allow-all rule decided alone and
// the minimum was silently ignored. A session that carries a minimum needs
// an agent listing safe-minimum, and is refused, saying why, on one that
// does not; a session without one starts on either.
func TestMinimumSessionNeedsAgentCapability(t *testing.T) {
	own := &contract.SafeActions{Mode: "hold", Rules: []contract.SafeRule{{Action: "allow", URL: "*://*/*"}}}
	withMinimum := *own
	withMinimum.Minimum = &contract.SafeActionsMinimum{Mode: "hold"}
	old := http.Header{}
	old.Set(contract.AgentCapabilitiesHeader, contract.AgentCapabilityExit+","+contract.AgentCapabilityAudio)
	current := http.Header{}
	current.Set(contract.AgentCapabilitiesHeader, strings.Join(contract.AgentCapabilities, ","))
	for name, tc := range map[string]struct {
		safe        *contract.SafeActions
		h           http.Header
		wantMissing string
	}{
		"minimum on an old image":     {&withMinimum, old, contract.AgentCapabilitySafeMinimum},
		"minimum on a current image":  {&withMinimum, current, ""},
		"own policy on an old image":  {own, old, ""},
		"no policy on an old image":   {nil, old, ""},
		"minimum on an unknown image": {&withMinimum, http.Header{}, contract.AgentCapabilitySafeMinimum},
	} {
		r := store.Session{ID: "s1"}
		r.Observe.SafeActions = tc.safe
		var needs []string
		if needsSafeMinimum(r) {
			needs = append(needs, contract.AgentCapabilitySafeMinimum)
		}
		if got := missingCapability(tc.h, needs); got != tc.wantMissing {
			t.Errorf("%s: missing %q, want %q", name, got, tc.wantMissing)
		}
	}
	if msg := capabilityRefusal(contract.AgentCapabilitySafeMinimum); !strings.Contains(msg, "minimum hold policy") || !strings.Contains(msg, "update the session image") {
		t.Fatal(msg)
	}
}
