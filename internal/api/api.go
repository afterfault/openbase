// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package api exposes the Browserbase v1 REST surface and the private agent listener.
package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/keys"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/search"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/web"
)

// API wires the two listeners to the same session authority.
type API struct {
	cfg     config.Config
	db      *store.Store
	service *session.Service
	rt      runtime.Runtime
	blobs   blob.Store
	gateway contract.Gateway
	signer  auth.Signer
	// platform holds the phase 4 services (SetPlatform).
	platform Platform
	// directories caches signed bot auth key directories.
	directories botAuthDirectories
	// keys manages the projects' data encryption keys (SetKeys).
	keys *keys.Manager
	// events stores and wakes sessions' activity streams; watch (SetWatcher)
	// keeps a session's browser watched while a stream is open.
	events eventHub
	// streams counts the open activity streams per session and per token.
	streams streamCounts
	watch   func(ctx context.Context, session string)
	// passkeys reaches sessions' passkey relays (SetPasskeyRelay).
	passkeys PasskeyRelay
	log      *slog.Logger
	// mcpChanged hears that a project's MCP settings changed (OnMCPSettings).
	mcpChanged func(project string)
	// pageOpeners reads a session's page targets and their openers (Pages);
	// nil reads them with gateway.PageOpeners.
	pageOpeners func(ctx context.Context, rec store.Session) (map[string]string, error)
}

// OnMCPSettings sets what hears that a project's MCP settings changed. Call
// it before serving.
func (a *API) OnMCPSettings(f func(project string)) { a.mcpChanged = f }

// New builds the handlers after reconciliation.
func New(cfg config.Config, db *store.Store, svc *session.Service, rt runtime.Runtime, b blob.Store, g contract.Gateway) *API {
	a := &API{cfg: cfg, db: db, service: svc, rt: rt, blobs: b, gateway: g, signer: auth.NewSigner(cfg.SecretKey)}
	if svc != nil {
		svc.SetActivity(a.Publish)
	}
	return a
}

type problem struct {
	code    int
	message string
}

func (p problem) Error() string     { return p.message }
func bad(text string) error         { return problem{http.StatusBadRequest, text} }
func unsupported(name string) error { return bad(name + " is not supported yet") }
func fail(w http.ResponseWriter, err error) {
	code, message := Problem(err)
	if after := RetryAfter(err); after > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(after))
	}
	write(w, code, map[string]any{"statusCode": code, "error": http.StatusText(code), "message": message})
}

// RetryAfter is the Retry-After value, in whole seconds, for a capacity
// refusal; 0 for any other error.
func RetryAfter(err error) int {
	var busy *store.Busy
	if !errors.As(err, &busy) || busy.RetryAfter <= 0 {
		return 0
	}
	return int((busy.RetryAfter + time.Second - 1) / time.Second)
}

// capacityMessage tells a refused create what is full and how long to
// wait: an MCP agent gets this text and no Retry-After header.
func capacityMessage(err error) string {
	var busy *store.Busy
	errors.As(err, &busy)
	var msg string
	switch {
	case errors.Is(err, store.ErrCapacity):
		msg = "project concurrency limit reached"
		if busy != nil && busy.Limit > 0 {
			msg = fmt.Sprintf("project concurrency limit reached (%d sessions)", busy.Limit)
		}
	case errors.Is(err, store.ErrStartCapacity) && busy != nil:
		msg = fmt.Sprintf("capacity: %d starting", busy.Starting)
	case errors.Is(err, store.ErrMemoryCapacity):
		msg = "capacity: the session host is low on memory"
	case busy != nil && busy.Limit > 0:
		msg = fmt.Sprintf("capacity: all %d sessions in use", busy.Limit)
	default:
		msg = "the server is at its session capacity"
	}
	if after := RetryAfter(err); after > 0 {
		return fmt.Sprintf("%s, retry in %d s", msg, after)
	}
	return msg + ", retry later"
}

// Problem maps an error to the HTTP status and message the API reports for it.
func Problem(err error) (int, string) {
	p := problem{http.StatusServiceUnavailable, "service unavailable"}
	switch {
	case errors.As(err, &p):
	case errors.Is(err, contract.ErrUnauthorized):
		p = problem{401, "unauthorized"}
	case errors.Is(err, contract.ErrNotFound), store.ProjectDeleted(err):
		p = problem{404, "resource not found"}
	case errors.Is(err, contract.ErrNotRunning):
		p = problem{409, "session is not running"}
	case errors.Is(err, store.ErrUnknownContext), errors.Is(err, store.ErrUnknownCertificate), errors.Is(err, store.ErrUnknownResourceMap):
		p = problem{400, err.Error()}
	case errors.Is(err, store.ErrBotAuthKeyLimit):
		p = problem{409, err.Error()}
	case errors.Is(err, store.ErrSecretExists):
		p = problem{409, err.Error()}
	case errors.Is(err, store.ErrBadCursor):
		p = problem{400, err.Error()}
	case errors.Is(err, store.ErrLabelExists), errors.Is(err, store.ErrContextNameExists):
		p = problem{409, err.Error()}
	case errors.Is(err, store.ErrContextInUse):
		p = problem{409, "context is in use by another session that persists it"}
	case errors.Is(err, store.ErrWebhookLimit):
		p = problem{400, "the project has reached its webhook endpoint limit (OPENBASE_WEBHOOK_MAX_ENDPOINTS)"}
	case errors.Is(err, store.ErrProjectBusy):
		p = problem{409, err.Error()}
	case errors.Is(err, store.ErrDefaultProject):
		p = problem{400, "the default project cannot be deleted; it holds OPENBASE_BOOTSTRAP_API_KEY"}
	case errors.Is(err, session.ErrProjectEnding):
		p = problem{503, err.Error()}
	case errors.Is(err, keys.ErrInvalid):
		p = problem{400, err.Error()}
	case keys.Refused(err):
		// The message names the key and the reason, never a token.
		p = problem{424, err.Error()}
	case errors.Is(err, store.ErrCapacity), errors.Is(err, store.ErrDeploymentCapacity):
		p = problem{429, capacityMessage(err)}
	case errors.Is(err, runtime.ErrUnsupported), errors.Is(err, session.ErrForkCount):
		p = problem{400, err.Error()}
	case errors.Is(err, session.ErrCheckpointsOff):
		p = problem{501, err.Error()}
	case errors.Is(err, session.ErrCheckpointExpired):
		p = problem{410, err.Error()}
	case errors.Is(err, session.ErrCheckpointBusy), errors.Is(err, session.ErrCheckpointStale), errors.Is(err, session.ErrForkAsleep),
		errors.Is(err, session.ErrCheckpointElsewhere):
		p = problem{409, err.Error()}
	case errors.Is(err, session.ErrStart):
		p = problem{503, "browser failed to start"}
		if f, ok := errors.AsType[session.StartError](err); ok {
			p.message += ": " + f.Detail
			if f.Retryable {
				p.message += ". " + startRetry
			}
		}
	}
	return p.code, p.message
}

// startRetry is what a caller can do about a start a busy host explains.
const startRetry = "Nothing was kept, so creating the session again is safe (with a new Idempotency-Key if you sent one). " +
	"If starts keep failing, the operator can raise OPENBASE_SESSION_START_TIMEOUT or keep browsers ready with OPENBASE_WARM_POOL_SIZE"

func write(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}
func bearer(r *http.Request) string {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if ok && strings.EqualFold(scheme, "Bearer") {
		return token
	}
	return ""
}

// PresentedKey is the API key a request presents, read as Authenticate
// reads it: X-BB-API-Key, else an Authorization Bearer token (any case).
func PresentedKey(r *http.Request) string {
	if key := r.Header.Get("X-BB-API-Key"); key != "" {
		return key
	}
	return bearer(r)
}

// KeyID identifies the API key a request presents without revealing it: a
// hex digest. Call it after Authenticate; it is empty without a key.
func KeyID(r *http.Request) string {
	key := PresentedKey(r)
	if key == "" {
		return ""
	}
	d := auth.Digest(key)
	return hex.EncodeToString(d[:16])
}

type endpoint func(http.ResponseWriter, *http.Request, store.Project) error

func (a *API) secured(fn endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), beganKey{}, time.Now()))
		p, err := a.Authenticate(r)
		if err == nil {
			err = fn(w, r, p)
		}
		if err != nil {
			serverTiming(w, r)
			fail(w, err)
		}
	}
}

type beganKey struct{}

// serverTiming reports the server's own time on an API request, from its
// arrival to its answer, as Server-Timing "app;dur=" in milliseconds, so a
// client can tell it from the network's time and its own. Error answers
// carry it, and so does a created session.
func serverTiming(w http.ResponseWriter, r *http.Request) {
	if began, ok := r.Context().Value(beganKey{}).(time.Time); ok {
		w.Header().Set("Server-Timing", fmt.Sprintf("app;dur=%.1f", float64(time.Since(began).Microseconds())/1000))
	}
}

// Authenticate resolves the project of a request from its API key: the
// X-BB-API-Key header or a bearer token, or the operator's admin key with an
// X-OpenBase-Project header. A projectId query parameter must name the same
// project.
func (a *API) Authenticate(r *http.Request) (store.Project, error) {
	key := r.Header.Get("X-BB-API-Key")
	if key == "" {
		key = bearer(r)
	}
	if key == "" {
		return store.Project{}, contract.ErrUnauthorized
	}
	var p store.Project
	var err error
	if project := r.Header.Get("X-OpenBase-Project"); project != "" {
		// The operator's admin key may act as any project (the dashboard).
		if !a.isAdmin(r) || uuid.Validate(project) != nil {
			return p, contract.ErrUnauthorized
		}
		p, err = a.db.ProjectByID(r.Context(), project)
	} else {
		p, err = a.db.Authenticate(r.Context(), auth.Digest(key))
	}
	if err != nil {
		return p, err
	}
	for _, id := range r.URL.Query()["projectId"] {
		if id != p.ID {
			return p, contract.ErrUnauthorized
		}
	}
	return p, nil
}
func body(w http.ResponseWriter, r *http.Request, dst any, optional bool) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		if optional && errors.Is(err, io.EOF) {
			return nil
		}
		return bad("expected a JSON object")
	}
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, dst) != nil {
		return bad("invalid JSON request fields")
	}
	if err := dec.Decode(&raw); !errors.Is(err, io.EOF) {
		return bad("expected a single JSON object")
	}
	return nil
}

// Public mounts the API and the approved WebSocket upgrade paths.
func (a *API) Public() http.Handler {
	m := http.NewServeMux()
	for pattern, fn := range map[string]endpoint{
		"POST /v1/sessions": a.create, "GET /v1/sessions": a.list,
		"GET /v1/sessions/{id}": a.get, "POST /v1/sessions/{id}": a.release,
		"GET /v1/sessions/{id}/debug": a.debug, "GET /v1/sessions/{id}/logs": a.getLogs,
		"GET /v1/x/sessions/{id}": a.extra,
		"POST /v1/extensions":     a.upload, "GET /v1/extensions/{id}": a.getExtension, "DELETE /v1/extensions/{id}": a.removeExtension,
		"GET /v1/projects": a.projects, "GET /v1/projects/{id}": a.getProject,
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
	a.adminRoutes(m)
	m.Handle("GET /dashboard/", web.Handler("/dashboard/"))
	m.Handle("GET /dashboard", http.RedirectHandler("/dashboard/", http.StatusMovedPermanently))
	a.observeRoutes(m)
	a.audioRoutes(m)
	a.cameraRoutes(m)
	a.replayRoutes(m)
	a.runRoutes(m)
	a.mcpRoutes(m)
	a.embedRoutes(m)
	a.tabRoutes(m)
	a.accountRoutes(m)
	a.navigationRoutes(m)
	a.privacyRoutes(m)
	a.atlasRoutes(m)
	a.encryptionRoutes(m)
	a.botAuthRoutes(m)
	for pattern, fn := range a.stealthRoutes() {
		m.HandleFunc(pattern, a.secured(fn))
	}
	a.bandwidthRoutes(m)
	for pattern, fn := range a.phase4Routes() {
		m.HandleFunc(pattern, a.secured(fn))
	}
	for pattern, fn := range a.platformRoutes() {
		m.HandleFunc(pattern, a.secured(fn))
	}
	for pattern, fn := range a.stateRoutes() {
		m.HandleFunc(pattern, a.secured(fn))
	}
	for pattern, fn := range a.onboardRoutes() {
		m.HandleFunc(pattern, a.secured(fn))
	}
	for pattern, fn := range a.checkpointRoutes() {
		m.HandleFunc(pattern, a.secured(fn))
	}
	m.HandleFunc("PUT /v1/x/contexts/{id}/upload", a.contextUploadGone)
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		body := map[string]any{"status": "ok"}
		// Search health is informational: a blocked engine does not make
		// the server unhealthy.
		if rep, ok := a.platform.Search.(search.Reporter); ok {
			body["search"] = rep.Health()
		}
		write(w, 200, body)
	})
	m.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if a.db.Ping(ctx) != nil || a.rt.Ping(ctx) != nil {
			fail(w, problem{503, "Postgres or Docker is unavailable"})
			return
		}
		write(w, 200, map[string]string{"status": "ready"})
	})
	webdriver := func(w http.ResponseWriter, _ *http.Request) {
		fail(w, problem{501, "Selenium WebDriver is not supported yet"})
	}
	m.HandleFunc("/webdriver", webdriver)
	m.HandleFunc("/webdriver/", webdriver)
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		connect := path == "/" || path == "/connect" || path == "/devtools/browser" || strings.HasPrefix(path, "/devtools/browser/") || strings.HasPrefix(path, "/devtools/page/")
		if connect && r.Method == http.MethodGet && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") && headerToken(r.Header.Values("Connection"), "upgrade") {
			a.gateway.ServeHTTP(w, r)
			return
		}
		fail(w, contract.ErrNotFound)
	})
	return m
}
func headerToken(values []string, token string) bool {
	for _, v := range values {
		for part := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// Internal serves only session-scoped downloads to authenticated agents.
func (a *API) Internal() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /internal/v1/sessions/{sessionId}/extensions/{extensionId}", func(w http.ResponseWriter, r *http.Request) {
		id, ext := r.PathValue("sessionId"), r.PathValue("extensionId")
		if !a.signer.VerifyAgent(id, bearer(r)) {
			fail(w, contract.ErrUnauthorized)
			return
		}
		record, err := a.db.Lookup(r.Context(), id)
		if err != nil {
			fail(w, err)
			return
		}
		if !record.Live() || record.ExtensionID != ext {
			fail(w, contract.ErrNotFound)
			return
		}
		f, err := a.blobs.Open(keys.ForProject(r.Context(), record.ProjectID), ext)
		if err != nil {
			fail(w, err)
			return
		}
		defer func() { _ = f.Close() }()
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.Copy(w, f)
	})
	a.stateInternal(m)
	m.HandleFunc("POST /internal/v1/sessions/{sessionId}/navigation-violations", a.receiveViolations)
	m.HandleFunc("POST /internal/v1/sessions/{sessionId}/challenges", a.receiveChallenges)
	m.HandleFunc("GET /internal/v1/sessions/{sessionId}/resource-map", a.serveResourceMap)
	m.HandleFunc("GET /internal/v1/sessions/{sessionId}/botauth-key", a.serveBotAuthKey)
	m.HandleFunc("POST /internal/v1/sessions/{sessionId}/crashes", a.receiveCrash)
	// Agents report safe-action records here, never on the public listener.
	m.HandleFunc("POST /internal/v1/sessions/{sessionId}/actions", a.receiveAction)
	m.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { fail(w, contract.ErrNotFound) })
	return m
}
func (a *API) projects(w http.ResponseWriter, _ *http.Request, p store.Project) error {
	write(w, 200, []store.Project{p})
	return nil
}
func (a *API) getProject(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if r.PathValue("id") != p.ID {
		return contract.ErrNotFound
	}
	write(w, 200, p)
	return nil
}
