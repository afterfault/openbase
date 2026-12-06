// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/config"
)

// verify_run calls the server it runs in. The public and connect URLs name
// it as outside clients see it (here a TLS name and a published port that
// nothing inside answers on); the self client reaches the listen address
// instead, keeping the URL's Host and query (the signed connect URL).
func TestSelfClientReachesListenAddress(t *testing.T) {
	var mu sync.Mutex
	var hosts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hosts = append(hosts, r.Host+" "+r.URL.RequestURI())
		mu.Unlock()
		if r.Header.Get("Upgrade") != "" {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			_ = c.Close(websocket.StatusNormalClosure, "")
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())

	for _, listen := range []string{"0.0.0.0:" + port, "127.0.0.1:" + port, ":" + port} {
		hosts = nil
		hc := selfClient(config.Config{ListenAddr: listen, PublicURL: "https://openbase.example.test", ConnectURL: "ws://127.0.0.1:1"})
		res, err := hc.Get("https://OpenBase.example.test/v1/sessions?x=1")
		if err != nil {
			t.Fatalf("%s: GET public URL: %v", listen, err)
		}
		_ = res.Body.Close()
		c, _, err := websocket.Dial(t.Context(), "ws://127.0.0.1:1/?signingKey=sk", &websocket.DialOptions{HTTPClient: hc}) //nolint:bodyclose // Dial owns the response body.
		if err != nil {
			t.Fatalf("%s: dial connect URL: %v", listen, err)
		}
		_ = c.CloseNow()
		got := strings.Join(hosts, "|")
		if got != "OpenBase.example.test /v1/sessions?x=1|127.0.0.1:1 /?signingKey=sk" {
			t.Fatalf("%s: server saw %q", listen, got)
		}
	}

	// Other hosts go where they point.
	hc := selfClient(config.Config{ListenAddr: "0.0.0.0:" + port, PublicURL: "http://127.0.0.1:1", ConnectURL: "ws://127.0.0.1:1"})
	if res, err := hc.Get("http://127.0.0.1:2/"); err == nil {
		_ = res.Body.Close()
		t.Fatal("a request for another host reached the listen address")
	}
}

func TestDialable(t *testing.T) {
	for in, want := range map[string]string{
		"0.0.0.0:8080": "127.0.0.1:8080", ":8080": "127.0.0.1:8080", "[::]:8080": "[::1]:8080",
		"127.0.0.1:9000": "127.0.0.1:9000", "10.0.0.5:8080": "10.0.0.5:8080", "bad": "",
	} {
		if got := dialable(in); got != want {
			t.Errorf("dialable(%q) = %q, want %q", in, got, want)
		}
	}
}
