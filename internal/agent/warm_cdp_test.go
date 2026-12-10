// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/coder/websocket"
)

func TestWarmCDPReusesPreDialedUpstream(t *testing.T) {
	var upstreamDials atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamDials.Add(1)
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			typ, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), typ, data); err != nil {
				return
			}
		}
	}))
	defer upstream.Close()
	wsEndpoint := "ws" + strings.TrimPrefix(upstream.URL, "http")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	a := &api{
		id:         "warm-1",
		auth:       sha256.Sum256([]byte("Bearer tok")),
		started:    make(chan struct{}),
		warm:       &warmSlot{ctx: ctx},
		warmCDPReq: make(chan string, 1),
	}
	go a.warmCDPLoop(ctx)
	a.primeWarmCDP(ctx, wsEndpoint)
	a.markReady(&browserVersion{Endpoint: wsEndpoint})

	if got := upstreamDials.Load(); got != 1 {
		t.Fatalf("upstream dials after prime = %d, want 1", got)
	}

	srv := httptest.NewServer(a)
	defer srv.Close()
	agentWS := "ws" + strings.TrimPrefix(srv.URL, "http") + contract.AgentPathBrowserCDP

	// First client reuses the pre-dialed connection; because the warm agent is
	// still unclaimed, warmCDPLoop replenishes one fresh warm connection in the
	// background.
	c1, _, err := websocket.Dial(ctx, agentWS, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer tok"}}}) //nolint:bodyclose // websocket.Dial closes the handshake response body
	if err != nil {
		t.Fatal(err)
	}
	if err := c1.Write(ctx, websocket.MessageText, []byte(`{"id":1,"method":"Browser.getVersion"}`)); err != nil {
		t.Fatal(err)
	}
	if _, msg, err := c1.Read(ctx); err != nil || !strings.Contains(string(msg), "Browser.getVersion") {
		t.Fatalf("echo: %q %v", msg, err)
	}
	_ = c1.CloseNow()

	// Wait for unclaimed warm agent replenishment.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.warmCDPMu.Lock()
		hasWarm := a.warmCDP != nil
		a.warmCDPMu.Unlock()
		if hasWarm {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := upstreamDials.Load(); got != 2 {
		t.Fatalf("upstream dials after unclaimed replenishment = %d, want 2", got)
	}

	// Claimed agent: next client reuses the replenished warm connection without
	// immediately triggering a new upstream dial.
	a.warm.claimed.Store(true)
	c2, _, err := websocket.Dial(ctx, agentWS, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer tok"}}}) //nolint:bodyclose // websocket.Dial closes the handshake response body
	if err != nil {
		t.Fatal(err)
	}
	if err := c2.Write(ctx, websocket.MessageText, []byte(`{"id":2,"method":"Browser.getVersion"}`)); err != nil {
		t.Fatal(err)
	}
	if _, msg, err := c2.Read(ctx); err != nil || !strings.Contains(string(msg), `"id":2`) {
		t.Fatalf("echo 2: %q %v", msg, err)
	}
	if got := upstreamDials.Load(); got != 2 {
		t.Fatalf("claimed client triggered extra dial: got %d, want 2", got)
	}
	_ = c2.CloseNow()
	cancel()
}
