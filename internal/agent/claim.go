// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// warmSlot is set on an agent started for a warm pool. Its launch settings
// fixed everything that needs a browser restart; a claim supplies the rest.
type warmSlot struct {
	launch  contract.SessionConfig
	claimed atomic.Bool
	ctx     context.Context
}

// claim turns a pooled agent into a session's agent exactly once: it swaps
// the identity and bearer token, applies the session's egress, self-connect
// key, recorder and navigation policy, and from then on refuses the pool token.
func (s *api) claim(w http.ResponseWriter, r *http.Request) {
	if s.warm == nil {
		wsrelay.HTTPError(w, http.StatusNotFound, "Unknown agent endpoint")
		return
	}
	if r.Method != http.MethodPost {
		wsrelay.HTTPError(w, 405, "POST required")
		return
	}
	var req contract.ClaimRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil || req.SessionID == "" ||
		strings.TrimSpace(req.Token) == "" || strings.ContainsAny(req.Token+req.SessionID, "\r\n\x00") {
		wsrelay.HTTPError(w, 400, "Invalid claim")
		return
	}
	if why := contract.WarmBypass(s.warm.launch, req.Config); why != "" {
		wsrelay.HTTPError(w, http.StatusConflict, "Session needs a fresh browser: "+why)
		return
	}
	v := s.ready.Load()
	if v == nil {
		wsrelay.HTTPError(w, 503, "Chromium unavailable")
		return
	}
	if !s.warm.claimed.CompareAndSwap(false, true) {
		wsrelay.HTTPError(w, http.StatusConflict, "Sandbox already claimed")
		return
	}
	st := s.state
	if st.egress != nil {
		if err := st.egress.configure(req.Config.Egress); err != nil {
			wsrelay.HTTPError(w, 400, "Invalid egress settings")
			return
		}
	}
	if s.self != nil && req.Config.SelfConnect != nil {
		if err := s.self.setDigest(req.Config.SelfConnect.SigningKeySHA256); err != nil {
			wsrelay.HTTPError(w, 400, "Invalid self-connect settings")
			return
		}
	}
	ident := identity{ID: req.SessionID, Token: req.Token}
	if eg := req.Config.Egress; eg != nil {
		ident.UsageURL, ident.ViolationsURL = eg.UsageURL, eg.ViolationsURL
	}
	st.setIdentity(ident)
	// Uptime in crash reports counts from the claim, not the pool's start.
	st.began.Store(time.Now().UnixNano())
	if st.tunnels != nil {
		st.tunnels.retarget(req.SessionID, req.Token)
	}
	s.setAuth(req.SessionID, req.Token)
	if eg := req.Config.Egress; eg != nil && eg.Navigation != nil {
		// Applied before the claim answers, so no client connects unenforced.
		if err := applyNavigation(withNavHooks(s.warm.ctx, st.navHooks()), v.Endpoint, eg.Navigation); err != nil {
			st.log.Error("navigation policy could not be applied to the claimed browser")
			wsrelay.HTTPError(w, 502, "Navigation policy could not be applied")
			return
		}
	}
	if obs := req.Config.Observe; obs != nil {
		rec := newRecorder(st, *obs)
		st.recorder.Store(rec)
		go rec.run(s.warm.ctx, v.Endpoint)
	}
	if ref := req.Config.Checkpoint; ref != nil {
		go st.checkpointCookies(s.warm.ctx, v.Endpoint, ref)
	}
	st.log.Info("pooled sandbox claimed", "sessionId", req.SessionID)
	w.WriteHeader(http.StatusOK)
}

// rebind gives a forked agent (a memory-snapshot restore of another
// session's sandbox) its new session's identity. Only the current token may
// ask, so only the control plane can: the old token stops working at once.
func (s *api) rebind(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wsrelay.HTTPError(w, 405, "POST required")
		return
	}
	var req contract.RebindRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil || req.SessionID == "" ||
		strings.TrimSpace(req.Token) == "" || strings.ContainsAny(req.Token+req.SessionID, "\r\n\x00") {
		wsrelay.HTTPError(w, 400, "Invalid rebind")
		return
	}
	// The fork's safe-action policy first: a refusal leaves the agent as
	// it was, and the control plane fails the fork rather than start it
	// on its source's policy.
	if req.SafeActions != nil {
		var hold *safeHold
		if s.state != nil {
			hold = s.state.safe.Load()
		}
		if err := hold.adopt(req.SafeActions); err != nil {
			code, msg := 400, "Invalid safe-action settings"
			if errors.Is(err, errForkPolicy) {
				code, msg = http.StatusConflict, err.Error()
			}
			wsrelay.HTTPError(w, code, msg)
			return
		}
	}
	if s.self != nil && req.SelfConnectSHA256 != "" {
		if err := s.self.setDigest(req.SelfConnectSHA256); err != nil {
			wsrelay.HTTPError(w, 400, "Invalid self-connect settings")
			return
		}
	}
	if st := s.state; st != nil {
		old := st.who()
		ident := identity{ID: req.SessionID, Token: req.Token, UsageURL: req.UsageURL, ViolationsURL: req.ViolationsURL}
		if ident.UsageURL == "" {
			ident.UsageURL = old.UsageURL
		}
		if ident.ViolationsURL == "" {
			ident.ViolationsURL = old.ViolationsURL
		}
		// A fork's held requests are copies of the parent's. Releasing one
		// would send the request a second time, so the fork fails them all,
		// starts with no records and lifts the parent's checkpoint seal.
		// The identity changes in the same step, so no record of either
		// session is reported as the other.
		st.safe.Load().resetAs(func() { st.setIdentity(ident) })
		if st.tunnels != nil {
			st.tunnels.retarget(req.SessionID, req.Token)
		}
		st.log.Info("forked sandbox rebound", "sessionId", req.SessionID)
	}
	s.setAuth(req.SessionID, req.Token)
	w.WriteHeader(http.StatusOK)
}

func (s *api) setAuth(id, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.id, s.auth = id, sha256.Sum256([]byte("Bearer "+token))
}

func (s *api) identity() (string, [sha256.Size]byte) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.id, s.auth
}

// identity is what the agent presents to the control plane.
type identity struct {
	ID, Token, UsageURL, ViolationsURL string
}

func (st *state) setIdentity(i identity) { st.ident.Store(&i) }

// navHooks reports refused navigations and ends the session when
// enforcement stops.
func (st *state) navHooks() navHooks {
	return navHooks{report: st.violations.add, lost: func(err error) {
		st.log.Error("navigation interceptor lost its browser connection", "error", err)
		select {
		case st.navLost <- struct{}{}:
		default:
		}
	}}
}

func (st *state) who() identity {
	if p := st.ident.Load(); p != nil {
		return *p
	}
	return identity{ID: st.cfg.ID, Token: st.cfg.Token}
}
