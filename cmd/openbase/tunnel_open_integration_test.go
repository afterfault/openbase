//go:build integration

// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/mcp"
)

// An agent behind the stdio bridge reaches a dev server on its own machine
// with one tool call: no shell, no CLI and no API key in its environment.
func TestTunnelOpenFromTheBridge(t *testing.T) {
	f := newStack(t)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<!doctype html><title>Dev server home</title><h1>Hello from the dev server</h1>")
	}))
	t.Cleanup(app.Close)
	port := app.Listener.Addr().(*net.TCPAddr).Port

	ctx, cancel := context.WithCancel(t.Context())
	ct, st := sdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- mcp.Bridge(ctx, mcp.BridgeOptions{BaseURL: f.base, APIKey: f.key, Local: st}) }()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "integration", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cs.Close()
		cancel()
		if err := <-done; err != nil {
			t.Logf("bridge returned: %v", err)
		}
	})
	a := agent{t, cs}

	a.call("session_create", nil)
	open, _ := a.call("tunnel_open", map[string]any{"port": port})
	if !strings.Contains(open, "attached") {
		t.Fatalf("tunnel_open: %s", open)
	}
	home := fmt.Sprintf("http://localhost:%d/", port)
	if nav, _ := a.call("navigate", map[string]any{"url": home}); !strings.Contains(nav, "Dev server home") {
		t.Fatalf("navigate through the tunnel: %s", nav)
	}
	// A second call for the port reuses the tunnel.
	if again, _ := a.call("tunnel_open", map[string]any{"port": port}); !strings.Contains(again, "attached") {
		t.Fatalf("tunnel_open again: %s", again)
	}
	list, _ := a.call("tunnels_list", nil)
	if n := strings.Count(list, fmt.Sprintf("port %d attached", port)); n != 1 {
		t.Fatalf("tunnels_list after two tunnel_open calls (want one tunnel): %s", list)
	}
	a.call("session_release", nil)
}
