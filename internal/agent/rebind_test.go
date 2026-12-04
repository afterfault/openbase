// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/safeaction"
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

// BugReportForkMinimum: a checkpoint fork restores its source's agent,
// which kept the source's compiled hold policy, and the rebind carried only
// the new identity. A fork of a session whose own allow-all rule let every
// POST through went on sending them after the project's minimum required
// holds. The rebind now carries the fork's policy and the agent enforces it,
// or refuses the rebind and keeps its source's identity.
func TestRebindAppliesTheForksHoldPolicy(t *testing.T) {
	allowAll := contract.SafeActions{Mode: "hold", Rules: []contract.SafeRule{{Action: "allow", URL: "*://*/*"}}}
	withMinimum := allowAll
	withMinimum.Minimum = &contract.SafeActionsMinimum{Mode: "hold"}
	holdGET := allowAll
	holdGET.Minimum = &contract.SafeActionsMinimum{Mode: "hold", Rules: []contract.SafeRule{{Action: "hold", Methods: []string{"GET"}, URL: "*://*/admin/*"}}}
	rebind := func(t *testing.T, a *api, sa *contract.SafeActions) (int, string) {
		t.Helper()
		raw, err := json.Marshal(contract.RebindRequest{SessionID: "fork-1", Token: "fork-token", SafeActions: sa})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, contract.AgentPathRebind, strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer src-token")
		w := httptest.NewRecorder()
		a.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	restored := func(t *testing.T, own *contract.SafeActions) (*api, *state) {
		t.Helper()
		st := newState(config.Agent{ID: "src", Token: "src-token"}, t.TempDir())
		if own != nil {
			h, err := newSafeHold(t.Context(), st, own)
			if err != nil || h == nil {
				t.Fatalf("hold: %v", err)
			}
			st.safe.Store(h)
		}
		return &api{id: "src", auth: sha256.Sum256([]byte("Bearer src-token")), state: st}, st
	}
	post := func(st *state) safeaction.Verdict {
		v, _, _ := st.safe.Load().policy.Load().ClassifyRequest("POST", "https://shop.test/buy", nil)
		return v
	}

	t.Run("minimum replaces the source's policy", func(t *testing.T) {
		a, st := restored(t, &allowAll)
		if post(st) != safeaction.Allow {
			t.Fatal("source policy should allow the POST")
		}
		if code, body := rebind(t, a, &withMinimum); code != http.StatusOK {
			t.Fatalf("rebind %d %s", code, body)
		}
		if v := post(st); v != safeaction.Hold {
			t.Fatalf("fork's POST verdict %v, want hold", v)
		}
		if id, _ := a.identity(); id != "fork-1" {
			t.Fatalf("identity %s", id)
		}
	})
	t.Run("no policy in the rebind keeps the source's", func(t *testing.T) {
		a, st := restored(t, &allowAll)
		if code, _ := rebind(t, a, nil); code != http.StatusOK || post(st) != safeaction.Allow {
			t.Fatalf("rebind %d, verdict %v", code, post(st))
		}
	})
	for name, tc := range map[string]struct {
		own, fork *contract.SafeActions
		want      string
	}{
		"source held nothing":         {nil, &withMinimum, "checkpointed without safe-action holds"},
		"GET hold the source skipped": {&allowAll, &holdGET, "GET, HEAD or OPTIONS"},
		"fork drops the holds":        {&allowAll, &contract.SafeActions{Mode: "off"}, "a fork keeps them"},
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			a, st := restored(t, tc.own)
			code, body := rebind(t, a, tc.fork)
			if code != http.StatusConflict || !strings.Contains(body, tc.want) {
				t.Fatalf("rebind %d %s, want 409 with %q", code, body, tc.want)
			}
			// Nothing changed: the agent is still its source's.
			if id, _ := a.identity(); id != "src" {
				t.Fatalf("identity %s after a refused rebind", id)
			}
			if tc.own != nil && post(st) != safeaction.Allow {
				t.Fatal("policy changed by a refused rebind")
			}
		})
	}
	if code, _ := rebind(t, func() *api { a, _ := restored(t, &allowAll); return a }(), &contract.SafeActions{Mode: "sometimes"}); code != http.StatusBadRequest {
		t.Fatalf("invalid policy: %d", code)
	}
	// The agent says it enforces the minimum, so a control plane can tell
	// it from an older image (session.needsSafeMinimum).
	if !slices.Contains(contract.AgentCapabilities, contract.AgentCapabilitySafeMinimum) {
		t.Fatal("agent does not list safe-minimum")
	}
}
