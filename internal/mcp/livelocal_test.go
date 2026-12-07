// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// startLive starts a connection's live view with no browser behind it and
// returns its address (127.0.0.1:port) and token.
func startLive(t *testing.T) (l *localSide, addr, token string) {
	t.Helper()
	l = &localSide{}
	u, err := l.liveURL()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.live.close() })
	pu, err := url.Parse(u)
	if err != nil {
		t.Fatal(err)
	}
	return l, pu.Host, strings.Trim(pu.Path, "/")
}

// serve sends one request to the view's handler as it arrives from the
// network: Host is what the client sent.
func serve(l *localSide, method, host, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://placeholder"+path, nil)
	r.Host = host
	w := httptest.NewRecorder()
	l.live.ServeHTTP(w, r)
	return w
}

// The live view listens on loopback only, its token is 128 random bits,
// and each view has its own.
func TestLocalLiveViewAddressAndToken(t *testing.T) {
	_, addr, token := startLive(t)
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("the view listens on %s, not on loopback", addr)
	}
	if len(token) != 32 || strings.Trim(token, "0123456789abcdef") != "" {
		t.Fatalf("token %q is not 128 bits of hex", token)
	}
	_, _, other := startLive(t)
	if other == token {
		t.Fatal("two views share a token")
	}
}

// Everything but the right token on the view's own host is refused: a
// web page that points a name of its own at 127.0.0.1 (DNS rebinding)
// sends that name as Host and gets 421 before the token is looked at; a
// request without the token, or with a wrong, short, longer or
// differently cased one, gets 404 on every path; only GET is served.
func TestLocalLiveViewRefusesStrangers(t *testing.T) {
	l, addr, token := startLive(t)
	port := addr[strings.LastIndex(addr, ":")+1:]
	wrong := []byte(token)
	wrong[0] ^= 1
	for _, c := range []struct {
		name, method, host, path string
		want                     int
	}{
		{"the page", http.MethodGet, addr, "/" + token + "/", http.StatusOK},
		{"the page by localhost", http.MethodGet, "localhost:" + port, "/" + token + "/", http.StatusOK},
		{"the state", http.MethodGet, addr, "/" + token + "/state", http.StatusOK},

		{"rebinding name", http.MethodGet, "attacker.example:" + port, "/" + token + "/", http.StatusMisdirectedRequest},
		{"rebinding name, stream", http.MethodGet, "attacker.example:" + port, "/" + token + "/stream", http.StatusMisdirectedRequest},
		{"rebinding name, state", http.MethodGet, "attacker.example:" + port, "/" + token + "/state", http.StatusMisdirectedRequest},
		{"localhost subdomain", http.MethodGet, "localhost.attacker.example:" + port, "/" + token + "/", http.StatusMisdirectedRequest},
		{"name ending in the address", http.MethodGet, "x" + addr, "/" + token + "/", http.StatusMisdirectedRequest},
		{"no port", http.MethodGet, "127.0.0.1", "/" + token + "/", http.StatusMisdirectedRequest},
		{"another port", http.MethodGet, "127.0.0.1:1", "/" + token + "/", http.StatusMisdirectedRequest},
		{"IPv6 loopback", http.MethodGet, "[::1]:" + port, "/" + token + "/", http.StatusMisdirectedRequest},
		{"no Host", http.MethodGet, "", "/" + token + "/", http.StatusMisdirectedRequest},

		{"no token", http.MethodGet, addr, "/", http.StatusNotFound},
		{"no token, stream", http.MethodGet, addr, "/stream", http.StatusNotFound},
		{"no token, state", http.MethodGet, addr, "/state", http.StatusNotFound},
		{"wrong token", http.MethodGet, addr, "/" + string(wrong) + "/", http.StatusNotFound},
		{"wrong token, stream", http.MethodGet, addr, "/" + string(wrong) + "/stream", http.StatusNotFound},
		{"short token", http.MethodGet, addr, "/" + token[:31] + "/", http.StatusNotFound},
		{"longer token", http.MethodGet, addr, "/" + token + "0/", http.StatusNotFound},
		{"upper-case token", http.MethodGet, addr, "/" + strings.ToUpper(token) + "/", http.StatusNotFound},
		{"token in the query", http.MethodGet, addr, "/?token=" + token, http.StatusNotFound},
		{"unknown path", http.MethodGet, addr, "/" + token + "/../x", http.StatusNotFound},

		{"POST", http.MethodPost, addr, "/" + token + "/", http.StatusMethodNotAllowed},
		{"PUT to the state", http.MethodPut, addr, "/" + token + "/state", http.StatusMethodNotAllowed},
	} {
		w := serve(l, c.method, c.host, c.path)
		if w.Code != c.want {
			t.Errorf("%s: %s %s Host %q: %d, want %d", c.name, c.method, c.path, c.host, w.Code, c.want)
		}
		if c.want != http.StatusOK && strings.Contains(w.Body.String(), "live view") {
			t.Errorf("%s: a refused request got the page: %s", c.name, w.Body.String())
		}
	}
}

// The page runs only its own script and style (a nonce per response), loads
// nothing from elsewhere, cannot be framed, sends no referrer and is not
// cached.
func TestLocalLiveViewPageHeaders(t *testing.T) {
	l, addr, token := startLive(t)
	a := serve(l, http.MethodGet, addr, "/"+token+"/")
	b := serve(l, http.MethodGet, addr, "/"+token+"/")
	csp := a.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "img-src 'self'", "connect-src 'self'", "base-uri 'none'", "form-action 'none'", "frame-ancestors 'none'", "script-src 'nonce-"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %s", csp, want)
		}
	}
	for _, bad := range []string{"unsafe-inline", "unsafe-eval", "*", "http:", "data:"} {
		if strings.Contains(csp, bad) {
			t.Errorf("CSP %q allows %s", csp, bad)
		}
	}
	if csp == b.Header().Get("Content-Security-Policy") {
		t.Error("two responses share a script nonce")
	}
	for k, v := range map[string]string{"X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer", "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff"} {
		if got := a.Header().Get(k); got != v {
			t.Errorf("%s: %q, want %q", k, got, v)
		}
	}
	if body := a.Body.String(); strings.Contains(body, token) {
		t.Error("the page repeats its token (it uses relative addresses)")
	}
	// A refusal carries the same headers, so a refused page cannot be framed
	// or cached either.
	if r := serve(l, http.MethodGet, addr, "/"); r.Header().Get("X-Frame-Options") != "DENY" || r.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("a refusal's headers: %v", r.Header())
	}
}

// Over the network the same holds: the right request gets the page; a
// wrong Host or token does not, and the view stops answering when it ends.
func TestLocalLiveViewOverTheNetwork(t *testing.T) {
	l, addr, token := startLive(t)
	get := func(host, path string) int {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return -1
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		return res.StatusCode
	}
	if c := get(addr, "/"+token+"/"); c != http.StatusOK {
		t.Fatalf("the page: %d", c)
	}
	if c := get("rebind.attacker.example", "/"+token+"/"); c != http.StatusMisdirectedRequest {
		t.Fatalf("a rebinding Host: %d", c)
	}
	if c := get(addr, "/"+strings.Repeat("0", 32)+"/"); c != http.StatusNotFound {
		t.Fatalf("a wrong token: %d", c)
	}
	l.live.close()
	if c := get(addr, "/"+token+"/"); c != -1 {
		t.Fatalf("the view answered after it closed: %d", c)
	}
}
