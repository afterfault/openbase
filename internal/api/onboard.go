// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// onboardRoutes serve openbase login and openbase contexts over REST: the
// project's contexts by name, and handoff links for a running session, which
// MCP clients get from the handoff tool.
func (a *API) onboardRoutes() map[string]endpoint {
	return map[string]endpoint{
		"GET /v1/x/contexts":                       a.listContexts,
		"POST /v1/x/sessions/{id}/handoffs":        a.createHandoff,
		"POST /v1/x/sessions/{id}/links/revoke":    a.revokeLinks,
		"POST /v1/x/links/revoke":                  a.revokeProjectLinks,
		"GET /v1/x/handoffs/{id}":                  a.getHandoff,
		"POST /v1/x/sessions/{id}/context/confirm": a.confirmContextSave,
	}
}

// confirmContextSave lets a session created with
// browserSettings.context.confirmSave save its context when it ends.
func (a *API) confirmContextSave(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if uuid.Validate(id) != nil {
		return contract.ErrNotFound
	}
	if err := a.db.ConfirmContextSave(r.Context(), p.ID, id); err != nil {
		if errors.Is(err, contract.ErrNotRunning) {
			return problem{http.StatusConflict, "the session is not running or did not ask to confirm its context save"}
		}
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) listContexts(w http.ResponseWriter, r *http.Request, p store.Project) error {
	q := r.URL.Query()
	limit := 100
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 1000 {
			return bad("limit must be between 1 and 1000")
		}
		limit = n
	}
	var name *string
	if q.Has("name") {
		n := q.Get("name")
		if n == "" || len(n) > 128 {
			return bad("name must be 1 to 128 characters")
		}
		name = &n
	}
	list, err := a.db.Contexts(r.Context(), p.ID, name, limit)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"data": list})
	return nil
}

type handoffResponse struct {
	store.Handoff
	Done    bool   `json:"done"`
	Expired bool   `json:"expired"`
	URL     string `json:"url,omitempty"`
}

// maxHandoffTTL is the longest a handoff link works, in seconds.
const maxHandoffTTL = 3600

func (a *API) createHandoff(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v struct {
		Message    *string
		TTLSeconds *int
		AllowInput *bool
	}
	if err := body(w, r, &v, false); err != nil {
		return err
	}
	if v.Message == nil || strings.TrimSpace(*v.Message) == "" || utf8.RuneCountInString(*v.Message) > 2000 {
		return bad("message must be 1 to 2000 characters")
	}
	ttl := 15 * time.Minute
	if v.TTLSeconds != nil {
		if *v.TTLSeconds < 60 || *v.TTLSeconds > maxHandoffTTL {
			return bad("ttlSeconds must be between 60 and 3600")
		}
		ttl = time.Duration(*v.TTLSeconds) * time.Second
	}
	id := r.PathValue("id")
	if uuid.Validate(id) != nil {
		return contract.ErrNotFound
	}
	s, err := a.db.Get(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	if s.Status != store.Running {
		return problem{http.StatusConflict, "the session is not running"}
	}
	h, link, err := a.CreateHandoff(r.Context(), store.Handoff{ProjectID: p.ID, SessionID: s.ID, Message: strings.TrimSpace(*v.Message),
		AllowInput: v.AllowInput == nil || *v.AllowInput}, ttl)
	if err != nil {
		return err
	}
	write(w, 201, handoffResponse{Handoff: h, URL: link})
	return nil
}

func (a *API) getHandoff(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if uuid.Validate(id) != nil {
		return contract.ErrNotFound
	}
	h, err := a.db.Handoff(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	write(w, 200, handoffResponse{Handoff: h, Done: h.DoneAt != nil, Expired: h.DoneAt == nil && time.Now().After(h.ExpiresAt)})
	return nil
}
