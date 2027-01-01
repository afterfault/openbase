// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package oauth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

const (
	hosted    = "https://claude.ai/api/mcp/auth_callback"
	challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
)

// fakeStore accepts the key "good" and records approvals.
type fakeStore struct {
	Store
	approved []store.OAuthApproval
	// connections are what a replayed refresh token ends; ended is what
	// the server was told about.
	connections, ended []store.MCPSession
}

func (f *fakeStore) ApproveOAuth(_ context.Context, a store.OAuthApproval) error {
	if string(a.Key) != string(auth.Digest("good")) {
		return contract.ErrUnauthorized
	}
	f.approved = append(f.approved, a)
	return nil
}

func (f *fakeStore) RefreshOAuth(context.Context, store.OAuthExchange) ([]store.MCPSession, error) {
	return f.connections, store.ErrOAuthGrant
}

func newServer(extra ...string) (*fakeStore, http.Handler) {
	f := &fakeStore{}
	m := http.NewServeMux()
	New(Options{Config: config.Config{PublicURL: "https://ob.example.com", SecretKey: strings.Repeat("k", 32), OAuthRedirects: extra}, Store: f,
		Ended: func(m []store.MCPSession) { f.ended = append(f.ended, m...) }}).Mount(m)
	return f, m
}

func send(h http.Handler, method, target, contentType, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func registerClient(t *testing.T, h http.Handler, name string, redirects ...string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"client_name": name, "redirect_uris": redirects})
	w := send(h, "POST", "/oauth/register", "application/json", string(body))
	var v struct {
		ID string `json:"client_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 201 || v.ID == "" {
		t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	return v.ID
}

func authorization(id, redirect string) url.Values {
	return url.Values{"client_id": {id}, "redirect_uri": {redirect}, "response_type": {"code"}, "state": {"st&te"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}, "resource": {"https://ob.example.com/mcp"}}
}

func TestMetadataNamesTheURLTheClientHas(t *testing.T) {
	_, h := newServer()
	for path, want := range map[string]string{
		"/.well-known/oauth-protected-resource":                    "https://ob.example.com/mcp",
		"/.well-known/oauth-protected-resource/mcp":                "https://ob.example.com/mcp",
		"/.well-known/oauth-protected-resource/mcp?profile=browse": "https://ob.example.com/mcp?profile=browse",
	} {
		var v struct {
			Resource string   `json:"resource"`
			Servers  []string `json:"authorization_servers"`
		}
		w := send(h, "GET", path, "", "")
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || v.Resource != want || len(v.Servers) != 1 || v.Servers[0] != "https://ob.example.com" {
			t.Errorf("%s: %s", path, w.Body)
		}
	}
	s := New(Options{Config: config.Config{PublicURL: "https://ob.example.com"}})
	r := httptest.NewRequest("POST", "/mcp?profile=browse", nil)
	if got := s.Challenge(r); got != `Bearer resource_metadata="https://ob.example.com/.well-known/oauth-protected-resource/mcp?profile=browse", scope="mcp"` {
		t.Errorf("challenge: %s", got)
	}
	r = httptest.NewRequest("POST", `/mcp?profile=x%22%0d%0aSet-Cookie:a`, nil)
	if got := s.Challenge(r); strings.ContainsAny(got, "\r\n") || strings.Count(got, `"`) != 4 {
		t.Errorf("a profile escaped the header value: %q", got)
	}
}

func TestRegistrationKeepsOnlyAllowedRedirects(t *testing.T) {
	_, h := newServer("https://chat.example.net/cb")
	for _, bad := range []string{"https://evil.example/cb", "https://claude.ai/other", "https://claude.ai.evil.example/api/mcp/auth_callback", "http://192.0.2.1/cb",
		"http://localhost.evil.example/cb", "http://user@localhost/cb", "javascript:alert(1)", "claude://cb", ""} {
		body, _ := json.Marshal(map[string]any{"redirect_uris": []string{bad}})
		if w := send(h, "POST", "/oauth/register", "application/json", string(body)); w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_redirect_uri") {
			t.Errorf("%q: %d %s", bad, w.Code, w.Body)
		}
	}
	for _, good := range []string{hosted, "https://chat.example.net/cb", "http://localhost:3118/callback", "http://127.0.0.1/callback", "http://[::1]:9/cb"} {
		registerClient(t, h, "x", good)
	}
	// One allowed address among others: the others are dropped, not kept.
	id := registerClient(t, h, "x", "https://evil.example/cb", hosted)
	if w := send(h, "GET", "/oauth/authorize?"+authorization(id, "https://evil.example/cb").Encode(), "", ""); w.Code != 400 || w.Header().Get("Location") != "" {
		t.Errorf("dropped redirect: %d %s", w.Code, w.Header().Get("Location"))
	}
}

func TestAuthorizeRefusesWithoutRedirecting(t *testing.T) {
	_, h := newServer()
	id := registerClient(t, h, "Claude", hosted)
	for name, v := range map[string]url.Values{
		"edited client": authorization("A"+id, hosted),
		"no client":     authorization("", hosted),
		"other address": authorization(id, "https://evil.example/cb"),
		"loopback":      authorization(id, "http://localhost:1/cb"),
	} {
		if w := send(h, "GET", "/oauth/authorize?"+v.Encode(), "", ""); w.Code != 400 || w.Header().Get("Location") != "" || strings.Contains(w.Body.String(), "<form") {
			t.Errorf("%s: %d, Location %q", name, w.Code, w.Header().Get("Location"))
		}
	}
	// A verified client hears what is wrong with its request.
	for want, edit := range map[string][2]string{
		"unsupported_response_type": {"response_type", "token"},
		"invalid_request":           {"code_challenge_method", "plain"},
		"invalid_target":            {"resource", "https://other.example/mcp"},
	} {
		v := authorization(id, hosted)
		v.Set(edit[0], edit[1])
		w := send(h, "GET", "/oauth/authorize?"+v.Encode(), "", "")
		u, err := url.Parse(w.Header().Get("Location"))
		if err != nil || w.Code != 303 || u.Host != "claude.ai" || u.Query().Get("error") != want || u.Query().Get("state") != "st&te" {
			t.Errorf("%s: %d %s", want, w.Code, u)
		}
	}
}

func TestConsent(t *testing.T) {
	f, h := newServer()
	id := registerClient(t, h, `<script>x</script>`, hosted, "http://localhost/callback")
	w := send(h, "GET", "/oauth/authorize?"+authorization(id, hosted).Encode(), "", "")
	page := w.Body.String()
	if w.Code != 200 || strings.Contains(page, "<script") || !strings.Contains(page, `class="host">claude.ai<`) {
		t.Fatalf("consent page: %d\n%s", w.Code, page)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") || !strings.HasSuffix(csp, "form-action 'self' https://claude.ai") {
		t.Errorf("CSP: %s", csp)
	}
	form := func(redirect, key, decision string) *httptest.ResponseRecorder {
		v := authorization(id, redirect)
		v.Set("key", key)
		v.Set("decision", decision)
		return send(h, "POST", "/oauth/authorize", "application/x-www-form-urlencoded", v.Encode())
	}
	if w = form(hosted, "wrong", "allow"); w.Code != 401 || strings.Contains(w.Body.String(), "wrong") || !strings.Contains(w.Body.String(), `role="alert"`) {
		t.Errorf("wrong key: %d", w.Code)
	}
	for _, decision := range []string{"deny", ""} {
		if w = form(hosted, "good", decision); !strings.Contains(w.Header().Get("Location"), "error=access_denied") {
			t.Errorf("decision %q: %s", decision, w.Header().Get("Location"))
		}
	}
	if len(f.approved) != 0 {
		t.Fatal("something was approved")
	}
	// A native app may listen on another port than it registered.
	for _, redirect := range []string{hosted, "http://localhost:3118/callback"} {
		w = form(redirect, " good\n", "allow")
		u, err := url.Parse(w.Header().Get("Location"))
		if err != nil || w.Code != 303 || !strings.HasPrefix(u.String(), redirect+"?") || !strings.HasPrefix(u.Query().Get("code"), auth.OAuthCodePrefix) || u.Query().Get("state") != "st&te" {
			t.Fatalf("approval: %d %s", w.Code, u)
		}
	}
	if len(f.approved) != 2 || f.approved[0].RedirectURI != hosted || f.approved[0].Challenge != challenge {
		t.Fatalf("approved: %+v", f.approved)
	}
}

func TestTokenRefusals(t *testing.T) {
	_, h := newServer()
	id := registerClient(t, h, "Claude", hosted)
	for want, v := range map[string]url.Values{
		"invalid_client":         {"client_id": {"x.y"}},
		"unsupported_grant_type": {"client_id": {id}, "grant_type": {"client_credentials"}},
		"invalid_target":         {"client_id": {id}, "grant_type": {"refresh_token"}, "resource": {"https://ob.example.com/v1"}},
	} {
		w := send(h, "POST", "/oauth/token", "application/x-www-form-urlencoded", v.Encode())
		if w.Code != 400 || !strings.Contains(w.Body.String(), `"`+want+`"`) {
			t.Errorf("%s: %d %s", want, w.Code, w.Body)
		}
	}
}

// A replayed token ends the grant, and with it the browsers the assistant
// opened, as revoking does.
func TestReplayEndsConnections(t *testing.T) {
	f, h := newServer()
	id := registerClient(t, h, "Claude", Redirects[0])
	refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {id}, "refresh_token": {"used"}}.Encode()
	if w := send(h, "POST", "/oauth/token", "application/x-www-form-urlencoded", refresh); w.Code != 400 || f.ended != nil {
		t.Fatalf("an unknown token: %d, ended %v", w.Code, f.ended)
	}
	f.connections = []store.MCPSession{{ID: "conn"}}
	if w := send(h, "POST", "/oauth/token", "application/x-www-form-urlencoded", refresh); w.Code != 400 || len(f.ended) != 1 {
		t.Fatalf("a replayed token: %d, ended %v", w.Code, f.ended)
	}
}
