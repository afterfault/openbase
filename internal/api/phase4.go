// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/fetch"
	"github.com/afterfault/openbase/internal/functions"
	"github.com/afterfault/openbase/internal/netguard"
	"github.com/afterfault/openbase/internal/search"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/webhook"
)

// Platform holds the phase 4 services: fetch, search, functions, webhooks.
type Platform struct {
	Guard  *netguard.Guard
	Search search.Backend
	// SearchPlan is the query planning mode (search.PlanAuto, PlanOff or
	// PlanAlways); empty is off.
	SearchPlan string
	Webhooks   *webhook.Dispatcher
	Functions  *functions.Manager
}

// SetPlatform installs the phase 4 services before Public is mounted.
func (a *API) SetPlatform(p Platform) { a.platform = p }

// strict decodes a JSON object and rejects keys outside allowed, so an
// option this server does not implement is never silently ignored.
func strict(w http.ResponseWriter, r *http.Request, dst any, optional bool, allowed ...string) (map[string]json.RawMessage, error) {
	var raw map[string]json.RawMessage
	if err := body(w, r, &raw, optional); err != nil {
		return nil, err
	}
	ok := map[string]bool{}
	for _, k := range allowed {
		ok[k] = true
	}
	for k := range raw {
		if !ok[k] {
			return nil, bad("unknown field " + k)
		}
	}
	if raw == nil {
		return raw, nil
	}
	b, _ := json.Marshal(raw)
	if err := json.Unmarshal(b, dst); err != nil {
		return nil, bad("invalid JSON request fields")
	}
	return raw, nil
}

func (a *API) phase4Routes() map[string]endpoint {
	return map[string]endpoint{
		"POST /v1/fetch":  a.fetch,
		"POST /v1/search": a.search,

		"POST /v1/webhooks": a.createWebhook, "GET /v1/webhooks": a.listWebhooks,
		"GET /v1/webhooks/{id}": a.getWebhook, "PATCH /v1/webhooks/{id}": a.updateWebhook, "DELETE /v1/webhooks/{id}": a.deleteWebhook,
		"POST /v1/webhooks/{id}/secret":                       a.rotateWebhook,
		"GET /v1/x/webhooks/{id}/deliveries":                  a.webhookDeliveries,
		"POST /v1/x/webhooks/{id}/deliveries/{did}/redeliver": a.redeliver,

		"POST /v1/secrets": a.createSecret, "GET /v1/secrets": a.listSecrets, "GET /v1/secrets/keypair": a.keypair,
		"GET /v1/secrets/{id}": a.getSecret, "PATCH /v1/secrets/{id}": a.updateSecret, "DELETE /v1/secrets/{id}": a.deleteSecret,

		"GET /v1/x/functions/invocations": a.listProjectInvocations,
		"POST /v1/functions/builds":       a.deployFunctions,
		"GET /v1/functions":               a.listFunctions,
		// Browserbase's function paths overlap (/v1/functions/{id}/versions
		// and /v1/functions/versions/{id}), which ServeMux rejects as a
		// conflict, so the rest dispatches by path segment.
		"GET /v1/functions/{rest...}":    a.functionRoute,
		"POST /v1/functions/{rest...}":   a.functionRoute,
		"DELETE /v1/functions/{rest...}": a.functionRoute,
	}
}

// SessionParams parses Browserbase session-create parameters as POST
// /v1/sessions does; the functions manager uses it for sessionCreateParams.
// The project's navigation policy applies to these sessions too.
func (a *API) SessionParams(ctx context.Context, p store.Project, raw json.RawMessage) (store.CreateParams, error) {
	var v createRequest
	if len(raw) > 0 && string(raw) != "null" {
		if raw[0] != '{' || json.Unmarshal(raw, &v) != nil {
			return store.CreateParams{}, bad("sessionCreateParams must be a session create object")
		}
	}
	return a.sessionParams(ctx, p, v)
}

// sessionParams resolves a create request the way every session is
// created, through POST /v1/sessions, the MCP session_create tool or the
// fetch API: its options, home exit, Web Bot Auth, stealth (with the
// project's default proxies) and human input.
func (a *API) sessionParams(ctx context.Context, p store.Project, v createRequest) (store.CreateParams, error) {
	nav, err := a.db.NavigationPolicy(ctx, p.ID)
	if err != nil {
		return store.CreateParams{}, err
	}
	hold, err := a.holdMinimum(ctx, p.ID)
	if err != nil {
		return store.CreateParams{}, err
	}
	in, err := v.params(a.cfg, p, nav, hold)
	if err != nil {
		return in, err
	}
	if sa := in.Observe.SafeActions; sa != nil {
		if err := a.checkSessionMandates(ctx, p.ID, sa.Mandates); err != nil {
			return in, err
		}
	}
	if err := a.checkExit(ctx, p.ID, v); err != nil {
		return in, err
	}
	if in.BotAuth, err = a.botAuthParams(ctx, p.ID, v.BrowserSettings.BotAuth); err != nil {
		return in, err
	}
	stealth, err := a.resolveStealth(ctx, p, v, in)
	if err != nil {
		return in, err
	}
	if stealth.proxies != nil {
		// A stealth session with no proxies of its own leaves through the
		// project's default ones.
		v.Proxies = stealth.proxies
		bot := in.BotAuth
		if in, err = v.params(a.cfg, p, nav, hold); err != nil {
			return in, err
		}
		in.BotAuth = bot
	}
	in.Observe.Stealth = stealth.options
	if h := v.BrowserSettings.HumanInput; h != nil {
		in.Observe.HumanInput, in.Observe.InstantInput = *h, !*h
	}
	in.Observe.Passkeys = v.BrowserSettings.Passkeys
	in.PublicBase, in.ConnectBase = a.cfg.PublicURL, a.cfg.ConnectURL
	return in, nil
}

// ---- Fetch ----

type fetchRequest struct {
	URL              string          `json:"url"`
	AllowRedirects   bool            `json:"allowRedirects"`
	AllowInsecureSSL bool            `json:"allowInsecureSsl"`
	Proxies          json.RawMessage `json:"proxies"`
	Format           *string         `json:"format"`
	Schema           json.RawMessage `json:"schema"`
	ContextID        string          `json:"contextId"`
	Engine           string          `json:"engine"`
	Timeout          *int            `json:"timeout"`
	Screenshot       bool            `json:"screenshot"`
}

type fetchBrowsers struct{ a *API }

func (b fetchBrowsers) Open(ctx context.Context, o fetch.BrowserOptions) (fetch.Browser, error) {
	a := b.a
	p, err := a.db.ProjectByID(ctx, o.ProjectID)
	if err != nil {
		return fetch.Browser{}, err
	}
	// A fetch is automation, even with a person's saved login.
	bs := map[string]any{"recordSession": false, "logSession": false, "viewport": map[string]int{"width": 1280, "height": 800}, "mode": "automation"}
	if o.AllowInsecureSSL {
		bs["ignoreCertificateErrors"] = true
	}
	if o.ContextID != "" {
		bs["context"] = map[string]any{"id": o.ContextID, "persist": false}
	}
	req := map[string]any{"timeout": 300, "browserSettings": bs}
	if len(o.Proxies) > 0 {
		req["proxies"] = json.RawMessage(o.Proxies)
	}
	raw, _ := json.Marshal(req)
	in, err := a.SessionParams(ctx, p, raw)
	if err != nil {
		return fetch.Browser{}, err
	}
	s, err := a.service.Create(ctx, in)
	if err != nil {
		return fetch.Browser{}, err
	}
	release := func() {
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, _ = a.service.Release(end, p.ID, s.ID)
	}
	if s.AgentURL == "" {
		release()
		return fetch.Browser{}, errors.New("fetch session has no agent address")
	}
	return fetch.Browser{SessionID: s.ID, Endpoint: "ws" + strings.TrimPrefix(s.AgentURL, "http") + contract.AgentPathBrowserCDP,
		Token: a.signer.AgentToken(s.ID), Close: release}, nil
}

func fetchFailure(err error) error {
	var fe *fetch.Error
	if errors.As(err, &fe) {
		return problem{fe.Status, fe.Message}
	}
	return err
}

func (a *API) fetch(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if a.platform.Guard == nil {
		return problem{501, "fetch is not enabled on this server"}
	}
	var v fetchRequest
	if _, err := strict(w, r, &v, false, "url", "allowRedirects", "allowInsecureSsl", "proxies", "format", "schema", "contextId", "engine", "timeout", "screenshot"); err != nil {
		return err
	}
	u, err := url.Parse(strings.TrimSpace(v.URL))
	if v.URL == "" || err != nil || !u.IsAbs() {
		return bad("url must be an absolute http or https URL")
	}
	format := "raw"
	if v.Format != nil {
		format = *v.Format
	}
	switch format {
	case "raw", "markdown", "text":
	case "json":
		return problem{501, "format json extracts with a model, which OpenBase does not call; use raw, markdown or text"}
	default:
		return bad("format must be raw, markdown, text or json")
	}
	if len(v.Schema) > 0 && string(v.Schema) != "null" {
		return problem{501, "schema extraction needs a model, which OpenBase does not call"}
	}
	engine := v.Engine
	if engine == "" {
		engine = "browser"
	}
	if engine != "browser" && engine != "http" {
		return bad("engine must be browser or http")
	}
	timeout := 60 * time.Second
	if v.Timeout != nil {
		if *v.Timeout < 1 || *v.Timeout > 120 {
			return bad("timeout must be between 1 and 120 seconds")
		}
		timeout = time.Duration(*v.Timeout) * time.Second
	}
	if v.ContextID != "" && uuid.Validate(v.ContextID) != nil {
		return bad("contextId must be a UUID")
	}
	if engine == "http" && (v.ContextID != "" || v.Screenshot) {
		return bad("contextId and screenshot need engine browser")
	}
	proxies := v.Proxies
	if string(proxies) == "false" || string(proxies) == "null" {
		proxies = nil
	}
	f := &fetch.Fetcher{Guard: a.platform.Guard, MaxBytes: a.cfg.FetchMaxBytes}
	if !a.cfg.EgressDisabled {
		f.Browsers = fetchBrowsers{a}
	}
	if err := f.CheckTarget(r.Context(), u); err != nil {
		return fetchFailure(err)
	}
	req := fetch.Request{URL: u, AllowRedirects: v.AllowRedirects, AllowInsecureSSL: v.AllowInsecureSSL, Format: format, Screenshot: v.Screenshot, Timeout: timeout, ContextID: v.ContextID}
	var res *fetch.Result
	browserOptions := fetch.BrowserOptions{ProjectID: p.ID, AllowInsecureSSL: v.AllowInsecureSSL, Proxies: proxies, ContextID: v.ContextID}
	if engine == "http" {
		if req.Routes, err = proxyRoutes(a.cfg, proxies); err != nil {
			return err
		}
		res, err = f.HTTP(r.Context(), req)
		// A site that refuses plain clients, or a page that needs its
		// scripts, gets one more try in a real browser; X-OpenBase-Engine
		// says which engine answered.
		if f.Browsers != nil && fetch.RetryInBrowser(res, err) {
			if b, berr := f.Browser(r.Context(), req, browserOptions); berr == nil {
				res, err = b, nil
			}
		}
	} else {
		res, err = f.Browser(r.Context(), req, browserOptions)
	}
	if err != nil {
		return fetchFailure(err)
	}
	res.ID = uuid.NewString()
	w.Header().Set("X-OpenBase-Final-Url", res.URL)
	w.Header().Set("X-OpenBase-Engine", res.Engine)
	write(w, 200, res)
	return nil
}

// ---- Search ----

type searchRequest struct {
	Query              string     `json:"query"`
	NumResults         *int       `json:"numResults"`
	IncludeDomains     []string   `json:"includeDomains"`
	ExcludeDomains     []string   `json:"excludeDomains"`
	StartPublishedDate *time.Time `json:"startPublishedDate"`
	EndPublishedDate   *time.Time `json:"endPublishedDate"`
	MaxAgeHours        *int       `json:"maxAgeHours"`
	Excerpts           *bool      `json:"excerpts"`
}

func domains(name string, list []string) error {
	if list == nil {
		return nil
	}
	if len(list) == 0 || len(list) > 1200 {
		return bad(name + " must have between 1 and 1200 domains")
	}
	for _, d := range list {
		if d == "" || len(d) > 512 || strings.ContainsAny(d, "/ :@") {
			return bad(name + " entries must be host names such as example.com")
		}
	}
	return nil
}

// maxSearchQuery is the longest /v1/search query. Multi-hop questions
// written out in full run past a keyword query's length.
const maxSearchQuery = 1000

// searchQuery checks a /v1/search query and returns it without surrounding
// space.
func searchQuery(raw string) (string, error) {
	q := strings.TrimSpace(raw)
	if q == "" || utf8.RuneCountInString(raw) > maxSearchQuery {
		return "", bad(fmt.Sprintf("query must be 1 to %d characters", maxSearchQuery))
	}
	return q, nil
}

func (a *API) search(w http.ResponseWriter, r *http.Request, _ store.Project) error {
	var v searchRequest
	known := []string{"query", "numResults", "includeDomains", "excludeDomains", "startPublishedDate", "endPublishedDate", "maxAgeHours", "excerpts"}
	unsupportedFields := []string{"category", "userLocation", "moderation", "objective", "provider", "mode"}
	raw, err := strict(w, r, &v, false, append(known, unsupportedFields...)...)
	if err != nil {
		return err
	}
	// strict accepts the unsupported names so the 400 can name them precisely.
	for _, k := range unsupportedFields {
		if _, ok := raw[k]; ok {
			return unsupported(k)
		}
	}
	if a.platform.Search == nil {
		return problem{501, "search needs a backend: set OPENBASE_SEARCH_URL to a SearXNG instance or OPENBASE_SEARCH_PROVIDER to a search provider (see docs/search.md)"}
	}
	q, err := searchQuery(v.Query)
	if err != nil {
		return err
	}
	n := 10
	if v.NumResults != nil {
		if *v.NumResults < 1 || *v.NumResults > 25 {
			return bad("numResults must be between 1 and 25")
		}
		n = *v.NumResults
	}
	if err := domains("includeDomains", v.IncludeDomains); err != nil {
		return err
	}
	if err := domains("excludeDomains", v.ExcludeDomains); err != nil {
		return err
	}
	start := v.StartPublishedDate
	if v.MaxAgeHours != nil {
		if *v.MaxAgeHours < 1 || *v.MaxAgeHours > 720 {
			return bad("maxAgeHours must be between 1 and 720")
		}
		t := time.Now().Add(-time.Duration(*v.MaxAgeHours) * time.Hour)
		if start == nil || t.After(*start) {
			start = &t
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	ctx, notes := search.WithNotes(ctx)
	results, searched, err := search.RunPlanned(ctx, a.platform.Search, search.Request{Query: q, NumResults: n, IncludeDomains: v.IncludeDomains, ExcludeDomains: v.ExcludeDomains,
		StartPublished: start, EndPublished: v.EndPublishedDate}, a.platform.SearchPlan)
	var nu *search.NoUsableError
	if errors.As(err, &nu) {
		return problem{503, nu.Error() + ". Search engines often block datacenter addresses: set a search provider, or run SearXNG where its engines answer (see docs/search.md)"}
	}
	if err != nil {
		return problem{502, "the search backend failed: " + err.Error()}
	}
	if l := notes.List(); len(l) > 0 {
		w.Header().Set("X-OpenBase-Search-Degraded", headerValue(strings.Join(l, "; "), 1024))
	}
	body := map[string]any{"requestId": uuid.NewString(), "query": v.Query, "results": results}
	if len(searched) > 0 {
		body["subQueries"] = searched
	}
	write(w, 200, body)
	return nil
}

// headerValue makes s safe as one header value: control characters become
// spaces and it is cut to at most n bytes on a rune boundary.
func headerValue(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// functionRoute dispatches /v1/functions/... by method and path segments.
func (a *API) functionRoute(w http.ResponseWriter, r *http.Request, p store.Project) error {
	seg := strings.Split(r.PathValue("rest"), "/")
	set := func(names ...string) {
		for i, n := range names {
			if n != "" {
				r.SetPathValue(n, seg[i])
			}
		}
	}
	var fn endpoint
	switch m, n := r.Method, len(seg); {
	case m == "GET" && n == 1 && seg[0] == "builds":
		fn = a.listBuilds
	case m == "GET" && n == 2 && seg[0] == "builds":
		set("", "id")
		fn = a.getBuild
	case m == "GET" && n == 3 && seg[0] == "builds" && seg[2] == "logs":
		set("", "id")
		fn = a.buildLogs
	case m == "GET" && n == 2 && seg[0] == "invocations":
		set("", "id")
		fn = a.getInvocation
	case m == "GET" && n == 3 && seg[0] == "invocations" && seg[2] == "logs":
		set("", "id")
		fn = a.invocationLogs
	case m == "GET" && n == 2 && seg[0] == "versions":
		set("", "id")
		fn = a.getVersion
	case m == "GET" && n == 3 && seg[0] == "versions" && seg[2] == "invocations":
		set("", "id")
		fn = a.versionInvocations
	case m == "GET" && n == 1 && seg[0] != "builds":
		set("id")
		fn = a.getFunction
	case m == "POST" && n == 2 && seg[1] == "invoke":
		set("id")
		fn = a.invokeFunction
	case m == "POST" && n == 2 && seg[1] == "secrets":
		set("id")
		fn = a.attachSecret
	case m == "GET" && n == 2 && seg[1] == "secrets":
		set("id")
		fn = a.functionSecrets
	case m == "DELETE" && n == 3 && seg[1] == "secrets":
		set("id", "", "secretId")
		fn = a.detachSecret
	case m == "GET" && n == 2 && seg[1] == "versions":
		set("id")
		fn = a.listVersions
	default:
		return contract.ErrNotFound
	}
	return fn(w, r, p)
}
