// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	_ "embed"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

//go:embed live/handoff.html
var handoffHTML []byte

// mcpRoutes serves what the MCP server hands to people and other tools:
// artifact downloads, handoff pages and the per-project MCP settings.
func (a *API) mcpRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /v1/x/artifacts/{id}", a.artifact)
	m.HandleFunc("GET /handoff/{id}", a.handoffPage)
	m.HandleFunc("GET /handoff/{id}/state", a.handoffState)
	m.HandleFunc("POST /handoff/{id}/done", a.handoffDone)
	m.HandleFunc("GET /v1/x/admin/projects/{id}/mcp", a.admin(a.adminMCP))
	m.HandleFunc("PUT /v1/x/admin/projects/{id}/mcp", a.admin(a.adminMCP))
}

// CreateSession creates a session from a JSON body shaped like POST
// /v1/sessions, as the given project, recording the API key id and MCP
// client label that started it.
func (a *API) CreateSession(ctx context.Context, p store.Project, raw json.RawMessage, creatorKey, creatorClient string) (store.Session, error) {
	var v createRequest
	if len(raw) > 0 && string(raw) != "null" {
		if raw[0] != '{' || json.Unmarshal(raw, &v) != nil {
			return store.Session{}, bad("invalid session options")
		}
	}
	if v.ProjectID != nil && *v.ProjectID != p.ID {
		return store.Session{}, contract.ErrUnauthorized
	}
	in, err := a.sessionParams(ctx, p, v)
	if err != nil {
		return store.Session{}, err
	}
	in.CreatorKey, in.CreatorClient = creatorKey, creatorClient
	return a.service.Create(ctx, in)
}

// Links returns a running session's CDP connect URL and the signed
// live-view links the MCP live_view tool gives the agent: watch only
// watches, control may also send input. Both open a view for liveLinkTTL.
// The agent can open them itself, so control is an agent link
// (auth.LiveAgent): it never takes control as a person, answers passkey
// requests or approves what decide_action may not.
func (a *API) Links(r store.Session) (connect, watch, control string) {
	v := a.response(r, false)
	if v.SigningKey == "" {
		return "", "", ""
	}
	return v.ConnectURL, a.liveLink(r, auth.LiveView, ""), a.liveLink(r, auth.LiveAgent, "")
}

// artifactLinkTTL is how long a signed artifact link works. Afterwards the
// artifact is still readable with the project's API key.
const artifactLinkTTL = 24 * time.Hour

// ArtifactURL returns a signed link that downloads an artifact without an API
// key until it expires.
func (a *API) ArtifactURL(id string) string {
	exp := time.Now().Add(artifactLinkTTL).Unix()
	return a.cfg.PublicURL + "/v1/x/artifacts/" + id + "?" + url.Values{"expires": {strconv.FormatInt(exp, 10)}, "token": {a.signer.ArtifactToken(id, exp)}}.Encode()
}

// GraderURL is the link an external grader posts a run's verdicts to.
func (a *API) GraderURL(runID string) string { return a.graderURL(runID) }

// DashboardURL returns the dashboard page of a session.
func (a *API) DashboardURL(project, session string) string {
	return a.cfg.PublicURL + "/dashboard/#/p/" + project + "/s/" + session
}

func (a *API) artifact(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var art store.Artifact
	var err error
	if token := r.URL.Query().Get("token"); token != "" {
		exp, perr := strconv.ParseInt(r.URL.Query().Get("expires"), 10, 64)
		if perr != nil || uuid.Validate(id) != nil || !a.signer.VerifyArtifact(id, token, exp, time.Now()) {
			fail(w, contract.ErrUnauthorized)
			return
		}
		art, err = a.db.ArtifactByID(r.Context(), id)
	} else {
		var p store.Project
		if p, err = a.Authenticate(r); err == nil {
			if uuid.Validate(id) != nil {
				err = contract.ErrNotFound
			} else {
				art, err = a.db.Artifact(r.Context(), p.ID, id)
			}
		}
	}
	if err != nil {
		fail(w, err)
		return
	}
	disposition := "inline"
	if r.URL.Query().Get("download") == "1" {
		disposition = "attachment"
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": art.Name}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self'; media-src 'self'")
	a.serveBlob(w, r, art.ID, art.ContentType)
}

// agentHandoff starts the secret of a handoff link an MCP tool made. The
// digest covers it, so whoever has the link cannot take it off.
const agentHandoff = "agent_"

// CreateHandoff stores a handoff for a running session and returns it with
// its shareable page URL. The secret appears only in that URL.
func (a *API) CreateHandoff(ctx context.Context, h store.Handoff, ttl time.Duration) (store.Handoff, string, error) {
	secret := make([]byte, 24)
	if _, err := rand.Read(secret); err != nil {
		return h, "", err
	}
	token, byAgent := hex.EncodeToString(secret), h.ByAgent
	if byAgent {
		token = agentHandoff + token
	}
	h.ExpiresAt = time.Now().Add(ttl)
	h, err := a.db.CreateHandoff(ctx, h, auth.Digest(token))
	if err != nil {
		return h, "", err
	}
	h.ByAgent = byAgent
	return h, a.cfg.PublicURL + "/handoff/" + h.ID + "?" + url.Values{"token": {token}}.Encode(), nil
}

func (a *API) openHandoff(ctx context.Context, id, token string) (store.Handoff, error) {
	if uuid.Validate(id) != nil || token == "" || len(token) > 128 {
		return store.Handoff{}, contract.ErrUnauthorized
	}
	h, err := a.db.HandoffByDigest(ctx, id, auth.Digest(token))
	if errors.Is(err, contract.ErrNotFound) {
		return h, problem{http.StatusNotFound, "this handoff link has expired or is not valid"}
	}
	h.ByAgent = strings.HasPrefix(token, agentHandoff)
	return h, err
}

func (a *API) handoffPage(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; frame-src 'self'")
	_, _ = w.Write(handoffHTML)
}

func (a *API) handoffState(w http.ResponseWriter, r *http.Request) {
	id, token := r.PathValue("id"), r.URL.Query().Get("token")
	h, err := a.openHandoff(r.Context(), id, token)
	if err != nil {
		fail(w, err)
		return
	}
	live := "/live/" + h.SessionID + "?" + url.Values{"handoff": {h.ID}, "token": {token}}.Encode()
	write(w, 200, map[string]any{"message": h.Message, "allowInput": h.AllowInput, "expiresAt": h.ExpiresAt,
		"done": h.DoneAt != nil, "liveUrl": live})
}

func (a *API) handoffDone(w http.ResponseWriter, r *http.Request) {
	h, err := a.openHandoff(r.Context(), r.PathValue("id"), r.URL.Query().Get("token"))
	if err != nil {
		fail(w, err)
		return
	}
	var v struct{ Note string }
	if err := body(w, r, &v, true); err != nil {
		fail(w, err)
		return
	}
	if utf8.RuneCountInString(v.Note) > 2000 {
		fail(w, bad("note must be at most 2000 characters"))
		return
	}
	if h, err = a.db.FinishHandoff(r.Context(), h.ID, strings.TrimSpace(v.Note)); err != nil {
		fail(w, err)
		return
	}
	// A person who took control from the handoff page (to answer passkey
	// requests, docs/passkeys.md) gives it back when they are done.
	a.handBack(r.Context(), h.SessionID)
	write(w, 200, map[string]any{"done": true, "doneAt": h.DoneAt})
}

// handBack gives control back to the agent when a person took it from a
// handoff page and the handoff is over: done, or expired while its page
// was open. The page itself gives control back when it is closed.
func (a *API) handBack(ctx context.Context, session string) {
	if c, err := a.db.Control(ctx, session); err == nil && c.Holder == store.HolderHuman && c.By == "handoff" {
		if rec, err := a.db.Lookup(ctx, session); err == nil {
			_, _ = a.SetControl(ctx, rec, store.HolderAgent, "handoff")
		}
	}
}

// adminMCP reads or sets a project's MCP settings. Evaluating arbitrary
// JavaScript through MCP is off until the operator turns it on.
func (a *API) adminMCP(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if uuid.Validate(id) != nil {
		return contract.ErrNotFound
	}
	if _, err := a.db.ProjectByID(r.Context(), id); err != nil {
		return err
	}
	if r.Method == http.MethodPut {
		var v struct{ Evaluate *bool }
		if err := body(w, r, &v, false); err != nil {
			return err
		}
		if v.Evaluate == nil {
			return bad("evaluate is required")
		}
		if err := a.db.SetMCPEvaluate(r.Context(), id, *v.Evaluate); err != nil {
			return fmt.Errorf("set mcp evaluate: %w", err)
		}
		if a.mcpChanged != nil {
			a.mcpChanged(id)
		}
	}
	on, err := a.db.MCPEvaluate(r.Context(), id)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"projectId": id, "evaluate": on})
	return nil
}
