// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package oauth is the sign-in hosted assistants (Claude and other MCP
// clients that cannot be given an API key) connect to /mcp with: an OAuth
// 2.1 authorization server with PKCE, dynamic client registration and
// rotating refresh tokens, for the MCP endpoint alone. A person approves a
// client on the consent page with a project API key; the client gets tokens
// for that project's /mcp and never sees the key. It is off unless
// OPENBASE_OAUTH is on (docs/guides/assistants.md).
package oauth

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/api"
	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// Scope is the one scope: the project's MCP tools.
const Scope = "mcp"

// Redirects are the hosted redirect URIs accepted without configuration:
// Claude's, for claude.ai, its desktop and mobile apps
// (https://claude.com/docs/connectors/building/authentication). Apps on the
// person's own machine may use a loopback address; any other client's has to
// be named in OPENBASE_OAUTH_REDIRECTS, so a stranger cannot send a person
// here to approve access for an address of the stranger's.
var Redirects = []string{"https://claude.ai/api/mcp/auth_callback"}

// Store is what the server keeps in Postgres (store.Store).
type Store interface {
	ApproveOAuth(ctx context.Context, a store.OAuthApproval) error
	ExchangeOAuthCode(ctx context.Context, x store.OAuthExchange) ([]store.MCPSession, error)
	RefreshOAuth(ctx context.Context, x store.OAuthExchange) ([]store.MCPSession, error)
	AuthenticateOAuth(ctx context.Context, digest []byte) (store.Project, string, error)
	OAuthGrants(ctx context.Context, project string) ([]store.OAuthGrant, error)
	RevokeOAuthGrant(ctx context.Context, project, id string) ([]store.MCPSession, error)
}

// Options are the server's parts.
type Options struct {
	Config config.Config
	Store  Store
	// Authenticate resolves an API key's project, for /v1/x/assistants.
	Authenticate func(*http.Request) (store.Project, error)
	// Ended is told of the MCP connections an assistant had when it was
	// revoked or a used code or token was presented again.
	Ended  func([]store.MCPSession)
	Logger *slog.Logger
}

// Server is the authorization server.
type Server struct {
	o         Options
	issuer    string
	signer    auth.Signer
	redirects []string
}

// New builds the server.
func New(o Options) *Server {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return &Server{o: o, issuer: o.Config.PublicURL, signer: auth.NewSigner(o.Config.SecretKey),
		redirects: append(slices.Clone(Redirects), o.Config.OAuthRedirects...)}
}

const (
	resourceMetadata = "/.well-known/oauth-protected-resource"
	mcpPath          = "/mcp"
)

// Mount adds the server's routes.
func (s *Server) Mount(m *http.ServeMux) {
	m.HandleFunc("GET "+resourceMetadata, s.resource)
	m.HandleFunc("GET "+resourceMetadata+mcpPath, s.resource)
	m.HandleFunc("GET /.well-known/oauth-authorization-server", s.metadata)
	m.HandleFunc("POST /oauth/register", s.register)
	m.HandleFunc("GET /oauth/authorize", s.authorize)
	m.HandleFunc("POST /oauth/authorize", s.approve)
	m.HandleFunc("POST /oauth/token", s.token)
	m.HandleFunc("GET /v1/x/assistants", s.secured(s.list))
	m.HandleFunc("DELETE /v1/x/assistants/{id}", s.secured(s.revoke))
}

func write(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// refuse answers with an OAuth error (RFC 6749, section 5.2).
func refuse(w http.ResponseWriter, code, description string) {
	write(w, http.StatusBadRequest, map[string]string{"error": code, "error_description": description})
}

// resourceURL is the MCP endpoint as a client configured with the given
// query (?profile=) names it: clients compare it with the URL they have.
func (s *Server) resourceURL(query string) string {
	u := s.issuer + mcpPath
	if q, err := url.ParseQuery(query); err == nil && q.Get("profile") != "" {
		u += "?" + url.Values{"profile": {q.Get("profile")}}.Encode()
	}
	return u
}

// Challenge is the WWW-Authenticate value of a 401 from the MCP endpoint,
// which starts a client's sign-in.
func (s *Server) Challenge(r *http.Request) string {
	meta := strings.Replace(s.resourceURL(r.URL.RawQuery), s.issuer, s.issuer+resourceMetadata, 1)
	c := `Bearer resource_metadata="` + meta + `", scope="` + Scope + `"`
	if r.Header.Get("Authorization") != "" {
		c += `, error="invalid_token"`
	}
	return c
}

func (s *Server) resource(w http.ResponseWriter, r *http.Request) {
	write(w, 200, map[string]any{
		"resource": s.resourceURL(r.URL.RawQuery), "resource_name": "OpenBase", "authorization_servers": []string{s.issuer},
		"scopes_supported": []string{Scope}, "bearer_methods_supported": []string{"header"}})
}

func (s *Server) metadata(w http.ResponseWriter, _ *http.Request) {
	write(w, 200, map[string]any{
		"issuer": s.issuer, "authorization_endpoint": s.issuer + "/oauth/authorize", "token_endpoint": s.issuer + "/oauth/token",
		"registration_endpoint": s.issuer + "/oauth/register", "scopes_supported": []string{Scope},
		"response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported": []string{"none"}, "code_challenge_methods_supported": []string{"S256"}})
}

// client is a registration. It is signed into the client_id, so anyone may
// register without the server storing anything.
type client struct {
	Name      string   `json:"n"`
	Redirects []string `json:"r"`
}

const (
	maxRedirects   = 8
	maxRedirectLen = 512
	maxClientID    = 8 << 10
)

// loopback reports whether u is a native app's redirect to the person's own
// machine (RFC 8252, section 7.3).
func loopback(u *url.URL) bool {
	h := u.Hostname()
	ip := net.ParseIP(h)
	return u.Scheme == "http" && (h == "localhost" || (ip != nil && ip.IsLoopback()))
}

// allowed reports whether the installation accepts a redirect URI at all.
func (s *Server) allowed(raw string) bool {
	if len(raw) > maxRedirectLen {
		return false
	}
	if slices.Contains(s.redirects, raw) {
		return true
	}
	u, err := url.Parse(raw)
	return err == nil && u.User == nil && u.Fragment == "" && loopback(u)
}

// registered reports whether a client registered the redirect URI. A
// loopback one may use any port (RFC 8252, section 7.3).
func (c client) registered(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(c.Redirects, func(have string) bool {
		if have == raw {
			return true
		}
		h, err := url.Parse(have)
		return err == nil && loopback(h) && loopback(u) && h.Hostname() == u.Hostname() && h.EscapedPath() == u.EscapedPath() && h.RawQuery == u.RawQuery
	})
}

// clientName cleans the name a client gives itself for display.
func clientName(name string) string {
	name = strings.Join(strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsGraphic(r) || unicode.IsSpace(r) }), " ")
	if r := []rune(name); len(r) > 60 {
		name = string(r[:60])
	}
	if name == "" {
		return "Unnamed app"
	}
	return name
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name      string   `json:"client_name"`
		Redirects []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		refuse(w, "invalid_client_metadata", "expected a JSON object with redirect_uris")
		return
	}
	c := client{Name: clientName(in.Name)}
	for _, raw := range in.Redirects {
		if s.allowed(raw) && len(c.Redirects) < maxRedirects {
			c.Redirects = append(c.Redirects, raw)
		}
	}
	if len(c.Redirects) == 0 {
		s.o.Logger.Warn("refused an assistant's registration: its redirect URI is not allowed (OPENBASE_OAUTH_REDIRECTS)", "client", c.Name, "redirects", len(in.Redirects))
		refuse(w, "invalid_redirect_uri", "none of the redirect_uris is allowed here; the server's operator can add one to OPENBASE_OAUTH_REDIRECTS")
		return
	}
	b, err := json.Marshal(c)
	if err != nil {
		refuse(w, "invalid_client_metadata", "could not read the registration")
		return
	}
	write(w, http.StatusCreated, map[string]any{
		"client_id": s.signer.OAuthClientID(b), "client_id_issued_at": time.Now().Unix(), "client_name": c.Name, "redirect_uris": c.Redirects,
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
		"token_endpoint_auth_method": "none", "scope": Scope})
}

func (s *Server) client(id string) (client, bool) {
	var c client
	if len(id) > maxClientID {
		return c, false
	}
	b, ok := s.signer.VerifyOAuthClientID(id)
	return c, ok && json.Unmarshal(b, &c) == nil
}

// request is an authorization request.
type request struct {
	ClientID, RedirectURI, State, Challenge, Resource string
	client                                            client
}

var challengeForm = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// parse checks an authorization request. problem, when set, is shown on the
// page and never sent to the redirect URI: until the client and its URI are
// verified there is nowhere safe to send it. code is an error for the
// client.
func (s *Server) parse(v url.Values) (q request, problem, code, detail string) {
	q = request{ClientID: v.Get("client_id"), RedirectURI: v.Get("redirect_uri"), State: v.Get("state"), Challenge: v.Get("code_challenge"), Resource: v.Get("resource")}
	var ok bool
	if q.client, ok = s.client(q.ClientID); !ok {
		return q, "This server does not know the app that sent you here. Remove the connector in the app and add it again.", "", ""
	}
	// allowed again, so taking a redirect out of the settings takes effect.
	if !s.allowed(q.RedirectURI) || !q.client.registered(q.RedirectURI) {
		return q, "The app asked to send you back to an address it did not register, or that this server does not allow.", "", ""
	}
	switch {
	case v.Get("response_type") != "code":
		return q, "", "unsupported_response_type", "response_type must be code"
	case v.Get("code_challenge_method") != "S256" || !challengeForm.MatchString(q.Challenge):
		return q, "", "invalid_request", "PKCE with code_challenge_method S256 is required"
	case !s.ours(q.Resource):
		return q, "", "invalid_target", "resource must be " + s.issuer + mcpPath
	}
	return q, "", "", ""
}

// ours reports whether a resource indicator (RFC 8707) names this MCP
// endpoint, or nothing.
func (s *Server) ours(resource string) bool {
	if resource == "" {
		return true
	}
	base, _, _ := strings.Cut(resource, "?")
	return strings.TrimRight(base, "/") == s.issuer+mcpPath || strings.TrimRight(base, "/") == s.issuer
}

// back is the redirect to the client with an answer.
func (q request) back(answer url.Values) string {
	u, err := url.Parse(q.RedirectURI)
	if err != nil {
		return ""
	}
	v := u.Query()
	for k := range answer {
		v.Set(k, answer.Get(k))
	}
	if q.State != "" {
		v.Set("state", q.State)
	}
	u.RawQuery = v.Encode()
	return u.String()
}

// answer sends the person back to the client. parse has checked that the
// address is one the installation allows and the client registered.
func (q request) answer(w http.ResponseWriter, r *http.Request, v url.Values) {
	http.Redirect(w, r, q.back(v), http.StatusSeeOther) //nolint:gosec // the target passed parse's allowlist
}

//go:embed consent.html
var consentHTML string

var consent = template.Must(template.New("consent").Parse(consentHTML))

type page struct {
	Problem  string // nothing to approve: why
	Error    string // the last attempt failed: why
	Client   string
	Host     string
	Loopback bool
	Server   string
	Fields   map[string]string
}

func (s *Server) show(w http.ResponseWriter, code int, q request, p page) {
	// form-action also covers the redirect after the form is sent.
	action := "'none'"
	if p.Problem == "" {
		u, err := url.Parse(q.RedirectURI)
		if err != nil {
			code, p.Problem = http.StatusBadRequest, "The app's address is not valid."
		} else {
			action = "'self' " + u.Scheme + "://" + u.Host
			p.Host, p.Loopback = u.Host, loopback(u)
		}
		p.Client = q.client.Name
		p.Fields = map[string]string{"client_id": q.ClientID, "redirect_uri": q.RedirectURI, "state": q.State, "code_challenge": q.Challenge,
			"code_challenge_method": "S256", "response_type": "code", "resource": q.Resource}
	}
	p.Server = strings.TrimPrefix(strings.TrimPrefix(s.issuer, "https://"), "http://")
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'; form-action "+action)
	w.WriteHeader(code)
	if err := consent.Execute(w, p); err != nil {
		s.o.Logger.Warn("could not write the consent page", "error", err.Error())
	}
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q, problem, code, detail := s.parse(r.URL.Query())
	switch {
	case problem != "":
		s.show(w, http.StatusBadRequest, q, page{Problem: problem})
	case code != "":
		q.answer(w, r, url.Values{"error": {code}, "error_description": {detail}})
	default:
		s.show(w, http.StatusOK, q, page{})
	}
}

// approve handles the consent form. The API key in it is the whole proof of
// who is asking: there is no cookie, so another site's form gets nothing.
func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		s.show(w, http.StatusBadRequest, request{}, page{Problem: "The form could not be read. Start again from the app."})
		return
	}
	q, problem, code, detail := s.parse(r.PostForm)
	if problem != "" {
		s.show(w, http.StatusBadRequest, q, page{Problem: problem})
		return
	}
	if code == "" && r.PostForm.Get("decision") != "allow" {
		code, detail = "access_denied", "the person did not allow it"
	}
	if code != "" {
		q.answer(w, r, url.Values{"error": {code}, "error_description": {detail}})
		return
	}
	grant, err := auth.NewOAuthToken(auth.OAuthCodePrefix)
	if err == nil {
		err = s.o.Store.ApproveOAuth(r.Context(), store.OAuthApproval{Key: auth.Digest(strings.TrimSpace(r.PostForm.Get("key"))), Client: q.client.Name,
			ClientDigest: auth.Digest(q.ClientID), RedirectURI: q.RedirectURI, Code: auth.Digest(grant), Challenge: q.Challenge})
	}
	switch {
	case errors.Is(err, contract.ErrUnauthorized):
		s.show(w, http.StatusUnauthorized, q, page{Error: "That is not an API key of a project on this server."})
	case err != nil:
		s.o.Logger.Error("could not record an assistant's approval", "error", err.Error())
		s.show(w, http.StatusServiceUnavailable, q, page{Error: "The server could not save the approval. Try again."})
	default:
		s.o.Logger.Info("a person let an assistant use /mcp", "client", q.client.Name)
		q.answer(w, r, url.Values{"code": {grant}})
	}
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		refuse(w, "invalid_request", "expected a form-encoded body")
		return
	}
	v := r.PostForm
	id := v.Get("client_id")
	if _, ok := s.client(id); !ok {
		refuse(w, "invalid_client", "unknown client_id; register again")
		return
	}
	if !s.ours(v.Get("resource")) {
		refuse(w, "invalid_target", "resource must be "+s.issuer+mcpPath)
		return
	}
	access, err := auth.NewOAuthToken(auth.OAuthAccessPrefix)
	refresh, err2 := auth.NewOAuthToken(auth.OAuthRefreshPrefix)
	if err = errors.Join(err, err2); err == nil {
		var ended []store.MCPSession
		x := store.OAuthExchange{ClientDigest: auth.Digest(id), Access: auth.Digest(access), Refresh: auth.Digest(refresh)}
		switch v.Get("grant_type") {
		case "authorization_code":
			sum := sha256.Sum256([]byte(v.Get("code_verifier")))
			x.Token, x.RedirectURI, x.Challenge = auth.Digest(v.Get("code")), v.Get("redirect_uri"), base64.RawURLEncoding.EncodeToString(sum[:])
			ended, err = s.o.Store.ExchangeOAuthCode(r.Context(), x)
		case "refresh_token":
			x.Token = auth.Digest(v.Get("refresh_token"))
			ended, err = s.o.Store.RefreshOAuth(r.Context(), x)
		default:
			refuse(w, "unsupported_grant_type", "grant_type must be authorization_code or refresh_token")
			return
		}
		s.end(ended)
	}
	switch {
	case errors.Is(err, store.ErrOAuthGrant):
		refuse(w, "invalid_grant", err.Error())
	case err != nil:
		s.o.Logger.Error("could not issue an assistant's tokens", "error", err.Error())
		write(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable", "error_description": "try again"})
	default:
		write(w, 200, map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(store.OAuthAccessTTL.Seconds()), "refresh_token": refresh, "scope": Scope})
	}
}

// IsToken reports whether a bearer credential is one of this server's
// access tokens rather than an API key.
func IsToken(credential string) bool { return strings.HasPrefix(credential, auth.OAuthAccessPrefix) }

// Authenticate returns the project and grant of an access token.
func (s *Server) Authenticate(ctx context.Context, token string) (store.Project, string, error) {
	return s.o.Store.AuthenticateOAuth(ctx, auth.Digest(token))
}

func (s *Server) secured(fn func(http.ResponseWriter, *http.Request, store.Project) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.o.Authenticate(r)
		if err == nil {
			err = fn(w, r, p)
		}
		if err != nil {
			code, message := api.Problem(err)
			write(w, code, map[string]any{"statusCode": code, "error": http.StatusText(code), "message": message})
		}
	}
}

func (s *Server) list(w http.ResponseWriter, r *http.Request, p store.Project) error {
	list, err := s.o.Store.OAuthGrants(r.Context(), p.ID)
	if err == nil {
		write(w, 200, map[string]any{"data": list})
	}
	return err
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if uuid.Validate(id) != nil {
		return contract.ErrNotFound
	}
	ended, err := s.o.Store.RevokeOAuthGrant(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	s.end(ended)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) end(ended []store.MCPSession) {
	if s.o.Ended != nil && len(ended) > 0 {
		s.o.Ended(ended)
	}
}
