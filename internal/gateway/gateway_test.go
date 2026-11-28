// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/coder/websocket"
)

type resolveFunc func(context.Context, string) (contract.SessionTarget, error)

func (f resolveFunc) ResolveSigningKey(ctx context.Context, k string) (contract.SessionTarget, error) {
	return f(ctx, k)
}
func (f resolveFunc) ResolveAPIKey(ctx context.Context, k, _ string) (contract.SessionTarget, error) {
	return f(ctx, k)
}

func TestAuthenticatedRelayPreservesTypes(t *testing.T) {
	token, key := rand.Text(), rand.Text()
	var dials atomic.Int32
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dials.Add(1)
		if r.URL.Path != "/cdp/page/target" || r.Header.Get("Authorization") != "Bearer "+token || r.URL.RawQuery != "" {
			t.Error("invalid upstream handshake")
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			typ, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), typ, b); err != nil {
				return
			}
		}
	}))
	defer agent.Close()
	g := New(Options{Directory: resolveFunc(func(_ context.Context, k string) (contract.SessionTarget, error) {
		switch k {
		case key:
			return contract.SessionTarget{SessionID: "one", AgentURL: agent.URL, AgentToken: token}, nil
		case "directory-failed":
			return contract.SessionTarget{}, errors.New("unavailable")
		default:
			return contract.SessionTarget{}, contract.ErrUnauthorized
		}
	})})
	server := httptest.NewServer(g)
	defer server.Close()
	addr := "ws" + strings.TrimPrefix(server.URL, "http") + "/devtools/page/target?signingKey="
	for k, status := range map[string]int{"bad": 401, "directory-failed": 502} {
		_, res, err := websocket.Dial(t.Context(), addr+k, nil)
		if err == nil || res == nil || res.StatusCode != status {
			t.Fatalf("expected %d", status)
		}
		_ = res.Body.Close()
	}
	if dials.Load() != 0 {
		t.Fatal("agent contacted before authentication")
	}
	c, _, err := websocket.Dial(t.Context(), addr+key, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"https://client.example"}}}) //nolint:bodyclose // Dial owns the response body.
	if err != nil {
		t.Fatal("authenticated upgrade failed")
	}
	defer func() { _ = c.CloseNow() }()
	// CDP commands are relayed as they are; binary frames (CBOR the CDP
	// filter cannot read) end the connection in every session.
	for _, data := range [][]byte{[]byte(`{"id":1,"method":"Page.navigate","params":{"url":"https://a.test/"}}`), []byte(`{"id":2,"method":"Runtime.evaluate","params":{"expression":"'chrome'"}}`)} {
		if err := c.Write(t.Context(), websocket.MessageText, data); err != nil {
			t.Fatal(err)
		}
		typ, out, err := c.Read(t.Context())
		if err != nil || typ != websocket.MessageText || !bytes.Equal(out, data) {
			t.Fatalf("message mismatch: %v %v", typ, err)
		}
	}
	if err := c.Write(t.Context(), websocket.MessageBinary, []byte{255, 0, 1}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Read(t.Context()); websocket.CloseStatus(err) != websocket.StatusUnsupportedData {
		t.Fatalf("binary frame: %v, want StatusUnsupportedData", err)
	}
}

func TestReleaseCancelsPendingDial(t *testing.T) {
	dialing := make(chan struct{})
	agent := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { close(dialing); <-r.Context().Done() }))
	defer agent.Close()
	g := New(Options{Directory: resolveFunc(func(context.Context, string) (contract.SessionTarget, error) {
		return contract.SessionTarget{SessionID: "s", AgentURL: agent.URL, AgentToken: rand.Text()}, nil
	})})
	server := httptest.NewServer(g)
	defer server.Close()
	result := make(chan int, 1)
	go func() {
		_, res, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http")+"/?signingKey="+rand.Text(), nil)
		if err != nil && res != nil {
			result <- res.StatusCode
			_ = res.Body.Close()
			return
		}
		result <- 0
	}()
	select {
	case <-dialing:
	case <-time.After(time.Second):
		t.Fatal("dial did not start")
	}
	if g.ActiveConnections("s") != 0 {
		t.Fatal("pending dial counted as connected")
	}
	g.CloseSession("s", contract.DisconnectSessionEnded)
	select {
	case status := <-result:
		if status != 410 {
			t.Fatalf("pending dial returned %d", status)
		}
	case <-time.After(time.Second):
		t.Fatal("release did not cancel upstream dial")
	}
}
