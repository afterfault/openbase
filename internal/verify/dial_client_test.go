// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/secret"
)

// rewrite sends every request to srv, keeping its Host header: the way a
// caller that reaches OpenBase by another address than its public one sets
// Options.HTTP.
type rewrite struct{ to string }

func (r rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Host = req.URL.Host
	req.URL.Scheme, req.URL.Host = "http", r.to
	return http.DefaultTransport.RoundTrip(req)
}

// The session's connect URL is dialled through Options.HTTP too, not only the
// API calls: a server running verify on itself reaches neither by their
// public names.
func TestRunDialsSessionThroughOptionsHTTP(t *testing.T) {
	const connect = "ws://openbase.invalid:9090/?signingKey=sk_test"
	var dialled atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Upgrade") != "":
			dialled.Store(r.Host + " " + r.URL.RequestURI())
			c, err := websocket.Accept(w, r, nil)
			if err == nil {
				_ = c.Close(websocket.StatusNormalClosure, "")
			}
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"s1","status":"RUNNING","projectId":"p1","signingKey":"sk_test","connectUrl":"`+connect+`"}`)
		default:
			_, _ = io.WriteString(w, "{}")
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	c := mustParse(t, "name: self\nsteps:\n  - goto: /\n")
	_, err := Run(t.Context(), Options{Base: "http://openbase.invalid:9090", Key: secret.New("k"), SHA: "abcdef1", Parallel: 1,
		HTTP:   &http.Client{Transport: rewrite{to: u.Host}},
		Checks: []CheckInput{{Check: c, Path: "check.yml", Target: "http://app.invalid/"}}, Out: filepath.Join(t.TempDir(), "proof")})
	if got, _ := dialled.Load().(string); got != "openbase.invalid:9090 /?signingKey=sk_test" {
		t.Fatalf("the connect URL was not dialled through Options.HTTP (saw %q; run: %v)", got, err)
	}
}
