//go:build integration

// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

var hiddenField = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)

// noRedirect answers with a redirect instead of following it: the redirect
// URI is the assistant's, not something these tests serve.
var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func postForm(ctx context.Context, target string, v url.Values) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(v.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return noRedirect.Do(req)
}

// signIn connects a hosted assistant to /mcp as the MCP SDK's own OAuth
// client does it: discovery from the 401, registration, the consent page
// (sent back filled in with key), and the code exchange.
func signIn(t *testing.T, f *stack, key string) (*sdkauth.AuthorizationCodeHandler, func() agent) {
	t.Helper()
	const redirect = "https://claude.ai/api/mcp/auth_callback"
	h, err := sdkauth.NewAuthorizationCodeHandler(&sdkauth.AuthorizationCodeHandlerConfig{
		DynamicClientRegistrationConfig: &sdkauth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{
			ClientName: "Test assistant", RedirectURIs: []string{redirect}, GrantTypes: []string{"authorization_code", "refresh_token"}}},
		RedirectURL: redirect,
		AuthorizationCodeFetcher: func(ctx context.Context, args *sdkauth.AuthorizationArgs) (*sdkauth.AuthorizationResult, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, args.URL, nil)
			if err != nil {
				return nil, err
			}
			res, err := noRedirect.Do(req)
			if err != nil {
				return nil, err
			}
			defer func() { _ = res.Body.Close() }()
			var page bytes.Buffer
			if _, err = page.ReadFrom(res.Body); err != nil {
				return nil, err
			}
			if res.StatusCode != 200 || !strings.Contains(page.String(), "Test assistant") {
				return nil, fmt.Errorf("consent page: %d %s", res.StatusCode, page.String())
			}
			v := url.Values{"key": {key}, "decision": {"allow"}}
			for _, m := range hiddenField.FindAllStringSubmatch(page.String(), -1) {
				v.Set(m[1], html.UnescapeString(m[2]))
			}
			done, err := postForm(ctx, f.base+"/oauth/authorize", v)
			if err != nil {
				return nil, err
			}
			_ = done.Body.Close()
			u, err := done.Location()
			if err != nil {
				return nil, fmt.Errorf("approval: HTTP %d: %w", done.StatusCode, err)
			}
			return &sdkauth.AuthorizationResult{Code: u.Query().Get("code"), State: u.Query().Get("state")}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return h, func() agent {
		t.Helper()
		c := sdk.NewClient(&sdk.Implementation{Name: "assistant", Version: "1"}, nil)
		cs, err := c.Connect(t.Context(), &sdk.StreamableClientTransport{Endpoint: f.base + "/mcp?profile=browse", OAuthHandler: h, MaxRetries: -1}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cs.Close() })
		return agent{t, cs}
	}
}

func accessToken(t *testing.T, h *sdkauth.AuthorizationCodeHandler) string {
	t.Helper()
	src, err := h.TokenSource(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tok, err := src.Token()
	if err != nil {
		t.Fatal(err)
	}
	return tok.AccessToken
}

// TestAssistantSignIn: an MCP client with no API key signs in through the
// consent page and lists tools; its token opens /mcp and nothing else, for
// the key's project only, survives a server restart and ends when revoked.
func TestAssistantSignIn(t *testing.T) {
	t.Setenv("OPENBASE_OAUTH", "on")
	f := newStack(t)
	res := f.json(t.Context(), "POST", "/mcp?profile=browse", "", `{}`)
	if want := `Bearer resource_metadata="` + f.base + `/.well-known/oauth-protected-resource/mcp?profile=browse", scope="mcp"`; res.status != 401 || res.header.Get("WWW-Authenticate") != want {
		t.Fatalf("without credentials: %d %q", res.status, res.header.Get("WWW-Authenticate"))
	}
	h, connect := signIn(t, f, f.key)
	a := connect()
	tools, err := a.cs.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) == 0 {
		t.Fatalf("tools: %v", err)
	}
	if out, _ := a.call("sessions_list", nil); out == "" {
		t.Fatal("sessions_list answered nothing")
	}
	token := accessToken(t, h)
	bearer := map[string]string{"Authorization": "Bearer " + token}
	for _, path := range []string{"/v1/sessions", "/v1/x/contexts", "/v1/x/assistants", "/v1/x/admin/projects"} {
		if r := f.call(t.Context(), "GET", path, "", nil, bearer); r.status != 401 && r.status != 403 {
			t.Errorf("the token opened %s: %d", path, r.status)
		}
	}
	f.call(t.Context(), "GET", "/v1/sessions", token, nil, nil).expect(t, 401, nil)

	var list struct {
		Data []struct{ ID, Client, ProjectID string }
	}
	f.call(t.Context(), "GET", "/v1/x/assistants", f.otherKey, nil, nil).expect(t, 200, &list)
	if len(list.Data) != 0 {
		t.Fatalf("another project lists the assistant: %+v", list.Data)
	}
	f.call(t.Context(), "GET", "/v1/x/assistants", f.key, nil, nil).expect(t, 200, &list)
	if len(list.Data) != 1 || list.Data[0].Client != "Test assistant" || list.Data[0].ProjectID != f.project {
		t.Fatalf("assistants: %+v", list.Data)
	}

	f.stop()
	f.start(t)
	if out, _ := a.call("sessions_list", nil); out == "" {
		t.Fatal("the sign-in did not survive a restart")
	}

	path := "/v1/x/assistants/" + list.Data[0].ID
	f.call(t.Context(), "DELETE", path, f.otherKey, nil, nil).expect(t, 404, nil)
	if r := f.call(t.Context(), "DELETE", path, f.key, nil, nil); r.status != 204 {
		t.Fatalf("revoke: %d %s", r.status, r.data)
	}
	if r := f.call(t.Context(), "POST", "/mcp", "", strings.NewReader(`{}`), bearer); r.status != 401 || !strings.Contains(r.header.Get("WWW-Authenticate"), "invalid_token") {
		t.Fatalf("a revoked token: %d %q", r.status, r.header.Get("WWW-Authenticate"))
	}
}

// TestAssistantSignInOff: without OPENBASE_OAUTH there is no sign-in to find.
func TestAssistantSignInOff(t *testing.T) {
	f := newStack(t)
	if r := f.json(t.Context(), "POST", "/mcp", "", `{}`); r.status != 401 || r.header.Get("WWW-Authenticate") != "" {
		t.Fatalf("/mcp: %d %q", r.status, r.header.Get("WWW-Authenticate"))
	}
	for _, path := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server", "/oauth/authorize", "/v1/x/assistants"} {
		f.call(t.Context(), "GET", path, f.key, nil, nil).expect(t, 404, nil)
	}
}

// TestAssistantKeepsLogin: a site signed in to in one conversation is still
// signed in for the next one, which is a new MCP connection and a new
// browser, and revoking the assistant closes the browser it has open.
func TestAssistantKeepsLogin(t *testing.T) {
	network := "openbase-assistant-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=assistant", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(gw, "0"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "s1", Path: "/", MaxAge: 3600, HttpOnly: true})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		if c, err := r.Cookie("sid"); errors.Is(err, http.ErrNoCookie) || c.Value != "s1" {
			_, _ = w.Write([]byte("<title>Portal</title><h1>Please sign in</h1>"))
			return
		}
		_, _ = w.Write([]byte("<title>Portal</title><h1>Welcome back</h1>"))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	site := "http://" + ln.Addr().String()
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	t.Setenv("OPENBASE_OAUTH", "on")
	f := newStackOn(t, network)
	_, connect := signIn(t, f, f.key)

	first := connect()
	saved := map[string]any{"contextId": "portal", "persistContext": true}
	first.call("session_create", saved)
	first.call("navigate", map[string]any{"url": site})
	if out, _ := first.call("snapshot", nil); !strings.Contains(out, "Please sign in") {
		t.Fatalf("a new context is signed in: %s", out)
	}
	first.call("navigate", map[string]any{"url": site + "/login"})
	first.call("session_release", nil)
	_ = first.cs.Close()
	// The release answers before the login is saved, and the context stays
	// in use until it is.
	rows := f.contexts(t, f.key, "?name=portal")
	if len(rows) != 1 {
		t.Fatalf("contexts: %+v", rows)
	}
	waitUnlocked(t, f, rows[0].ID)

	next := connect()
	next.call("session_create", saved)
	next.call("navigate", map[string]any{"url": site})
	if out, _ := next.call("snapshot", nil); !strings.Contains(out, "Welcome back") {
		t.Fatalf("the login was not kept: %s", out)
	}

	// A conversation that forgets session_create is told of the login, and
	// one that asks for it while it is in use is told how to go on.
	third := connect()
	if out, _ := third.call("navigate", map[string]any{"url": site}); !strings.Contains(out, `saved logins: "portal"`) {
		t.Fatalf("navigate without session_create: %s", out)
	}
	// The project runs two sessions at once, and a full project is reported
	// before a login in use.
	third.call("session_release", nil)
	msg := third.fail("session_create", saved)
	held := regexp.MustCompile(`call session_use with sessionId=([0-9a-f-]{36}) and force=true;`).FindStringSubmatch(msg)
	if held == nil {
		t.Fatalf("session_create does not name the session that holds the login: %s", msg)
	}
	third.call("session_use", map[string]any{"sessionId": held[1], "force": true})
	if out, _ := third.call("snapshot", nil); !strings.Contains(out, "Welcome back") {
		t.Fatalf("the session in use, continued: %s", out)
	}

	var list struct{ Data []struct{ ID string } }
	f.call(t.Context(), "GET", "/v1/x/assistants", f.key, nil, nil).expect(t, 200, &list)
	if len(list.Data) != 1 {
		t.Fatalf("assistants: %+v", list.Data)
	}
	if r := f.call(t.Context(), "DELETE", "/v1/x/assistants/"+list.Data[0].ID, f.key, nil, nil); r.status != 204 {
		t.Fatalf("revoke: %d", r.status)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		var running []json.RawMessage
		f.call(t.Context(), "GET", "/v1/sessions?status=RUNNING", f.key, nil, nil).expect(t, 200, &running)
		if len(running) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the revoked assistant's browser is still running")
		}
		time.Sleep(200 * time.Millisecond)
	}
}
