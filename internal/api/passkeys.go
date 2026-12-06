// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/passkey"
	"github.com/afterfault/openbase/internal/store"
)

// Passkey event types (docs/passkeys.md).
const (
	EventPasskeyRequested = browser.EventPasskeyRequested
	EventPasskeyEnded     = browser.EventPasskeyEnded
)

// PasskeyRelay reaches the passkey relay of sessions' browsers.
type PasskeyRelay interface {
	Passkeys(ctx context.Context, session string) ([]passkey.Request, error)
	Passkey(ctx context.Context, session string, id int64) (passkey.Request, error)
	// AnswerPasskey answers a request with a credential made for it: on
	// its origin or one of appOrigins (related origins).
	AnswerPasskey(ctx context.Context, session string, id int64, response []byte, appOrigins []string) error
	DeclinePasskey(ctx context.Context, session string, id int64) error
	// RefusePasskeys refuses the requests waiting, when the person gives
	// control back.
	RefusePasskeys(ctx context.Context, session string) error
}

// SetPasskeyRelay sets how the passkey endpoints reach sessions' browsers.
func (a *API) SetPasskeyRelay(r PasskeyRelay) { a.passkeys = r }

// passkeyResponseLimit bounds a passkey answer: a credential's JSON is a
// few kilobytes, more with a large attestation.
const passkeyResponseLimit = 64 << 10

// livePasskeys lists the passkey requests waiting for the person (GET
// /live/{id}/passkeys), reads one with its options (GET
// /live/{id}/passkeys/{req}) or answers it (POST): {"response": the
// credential's toJSON()} or {"decline": true}. Every call needs a control
// link minted for a person (not the agent's live_view link or signing key)
// and a person holding control; the agent alone never reaches them.
func (a *API) livePasskeys(w http.ResponseWriter, r *http.Request) {
	if !a.cors(w, r) {
		fail(w, problem{http.StatusForbidden, "origin not allowed; see OPENBASE_LIVE_ALLOWED_ORIGINS"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	rec, access, err := a.live(r)
	if err != nil {
		fail(w, err)
		return
	}
	if !access.input {
		fail(w, problem{http.StatusForbidden, "this link can only watch; passkey requests need a control link"})
		return
	}
	if access.key {
		// The signing key is the agent's credential: never a person's.
		fail(w, problem{http.StatusForbidden, "passkey requests are answered from a control link a person opened, not with the session's signing key"})
		return
	}
	if !access.person {
		// Nor is a link the agent minted with live_view.
		fail(w, problem{http.StatusForbidden, "this link was made for the agent (live_view): passkey requests are answered from an embed control link or a handoff link"})
		return
	}
	if a.passkeys == nil || !rec.Observe.Passkeys {
		fail(w, problem{http.StatusNotFound, "this session has no passkey relay; create it with browserSettings.passkeys"})
		return
	}
	c, err := a.db.Control(r.Context(), rec.ID)
	if err != nil {
		fail(w, err)
		return
	}
	if c.Holder != store.HolderHuman {
		fail(w, problem{http.StatusConflict, "passkey requests are answered only while a person holds control; take control first"})
		return
	}
	ctx := r.Context()
	raw := r.PathValue("req")
	if raw == "" {
		list, err := a.passkeys.Passkeys(ctx, rec.ID)
		if err != nil {
			fail(w, passkeyProblem(err))
			return
		}
		out := make([]passkey.Request, len(list))
		for i, p := range list {
			p.Options = nil
			out[i] = p
		}
		write(w, http.StatusOK, map[string]any{"requests": out})
		return
	}
	id, err := strconv.ParseInt(raw, 10, 32)
	if err != nil {
		fail(w, contract.ErrNotFound)
		return
	}
	if r.Method == http.MethodGet {
		p, err := a.passkeys.Passkey(ctx, rec.ID, id)
		if err != nil {
			fail(w, passkeyProblem(err))
			return
		}
		write(w, http.StatusOK, p)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, passkeyResponseLimit+1))
	if err != nil || len(body) > passkeyResponseLimit {
		fail(w, bad("the answer must be a JSON object of at most 64 KiB"))
		return
	}
	var v struct {
		Response json.RawMessage `json:"response"`
		Decline  bool            `json:"decline"`
	}
	if json.Unmarshal(body, &v) != nil || (v.Decline == (len(v.Response) > 0)) {
		fail(w, bad("send {\"response\": the credential's toJSON()} or {\"decline\": true}"))
		return
	}
	if v.Decline {
		err = a.passkeys.DeclinePasskey(ctx, rec.ID, id)
	} else {
		err = a.passkeys.AnswerPasskey(ctx, rec.ID, id, v.Response, a.appOrigins())
	}
	if err != nil {
		fail(w, passkeyProblem(err))
		return
	}
	outcome := "completed"
	if v.Decline {
		outcome = "declined"
	}
	write(w, http.StatusOK, map[string]any{"requestId": raw, "outcome": outcome})
}

// appOrigins are the origins a person's page may answer a passkey request
// from with related origins (docs/passkeys.md): the public URL, where the
// live viewer is served, and the origins allowed to embed it
// (OPENBASE_LIVE_ALLOWED_ORIGINS).
func (a *API) appOrigins() []string {
	out := slices.Clone(a.cfg.LiveOrigins)
	if u, err := url.Parse(a.cfg.PublicURL); err == nil {
		if own, err := config.Origin(u.Scheme + "://" + u.Host); err == nil {
			out = append(out, own)
		}
	}
	return out
}

func passkeyProblem(err error) error {
	var re *browser.PasskeyResponseError
	switch {
	case errors.As(err, &re):
		return bad(re.Error())
	case errors.Is(err, browser.ErrPasskeyGone):
		return problem{http.StatusGone, "the passkey request has ended: it was answered, cancelled by the page or timed out"}
	case errors.Is(err, browser.ErrPasskeyElsewhere):
		return problem{http.StatusServiceUnavailable, "the passkey request is held by another server of this deployment; retry shortly"}
	case errors.Is(err, browser.ErrNoRelay):
		return problem{http.StatusServiceUnavailable, "the session's passkey relay is not reachable now; retry shortly"}
	case errors.Is(err, contract.ErrNotRunning), errors.Is(err, contract.ErrNotFound):
		return err
	}
	if strings.Contains(err.Error(), "context") {
		return problem{http.StatusServiceUnavailable, "the session's browser did not answer; retry shortly"}
	}
	return problem{http.StatusBadGateway, "the session's browser refused the passkey answer"}
}
