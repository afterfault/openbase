// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Clients such as Claude Code put a numeric progressToken in every tools/call.
// JSON decodes it as float64; the bridge must forward it, not crash.
func TestBridgeForwardsProgressToken(t *testing.T) {
	var mu sync.Mutex
	var got []any
	remote := sdk.NewServer(&sdk.Implementation{Name: "remote", Version: "test"}, nil)
	remote.AddTool(&sdk.Tool{Name: "echo", InputSchema: &jsonschema.Schema{Type: "object"}}, func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		mu.Lock()
		got = append(got, req.Params.GetProgressToken())
		mu.Unlock()
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "ok"}}}, nil
	})
	hs := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return remote }, nil))
	defer hs.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ct, st := sdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- Bridge(ctx, BridgeOptions{BaseURL: hs.URL, APIKey: "k", Local: st}) }()

	cs, err := sdk.NewClient(&sdk.Implementation{Name: "client", Version: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	for _, tok := range []any{1, "tok-a", nil} {
		p := &sdk.CallToolParams{Name: "echo", Arguments: map[string]any{}}
		if tok != nil {
			p.SetProgressToken(tok)
		}
		res, err := cs.CallTool(ctx, p)
		if err != nil {
			t.Fatalf("call with token %v: %v", tok, err)
		}
		if res.IsError {
			t.Fatalf("call with token %v: tool error %v", tok, res.Content)
		}
	}
	_ = cs.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Logf("bridge returned: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("bridge did not return after the client closed")
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"1", "tok-a", "<nil>"}
	if len(got) != len(want) {
		t.Fatalf("remote saw %d calls, want %d", len(got), len(want))
	}
	for i, w := range want {
		if s := fmt.Sprint(got[i]); s != w {
			t.Errorf("call %d: remote saw progress token %q, want %q", i, s, w)
		}
	}
}

// The bridge serves tunnel_open itself when the server has tunnel_attach,
// and says plainly when nothing listens on the port.
func TestBridgeTunnelOpen(t *testing.T) {
	for _, withAttach := range []bool{true, false} {
		remote := sdk.NewServer(&sdk.Implementation{Name: "remote", Version: "test"}, nil)
		remote.AddTool(&sdk.Tool{Name: "navigate", InputSchema: &jsonschema.Schema{Type: "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{}, nil
		})
		if withAttach {
			remote.AddTool(&sdk.Tool{Name: "tunnel_attach", InputSchema: &jsonschema.Schema{Type: "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				return &sdk.CallToolResult{}, nil
			})
		}
		hs := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return remote }, nil))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		ct, st := sdk.NewInMemoryTransports()
		done := make(chan error, 1)
		go func() { done <- Bridge(ctx, BridgeOptions{BaseURL: hs.URL, APIKey: "k", Local: st}) }()
		cs, err := sdk.NewClient(&sdk.Implementation{Name: "client", Version: "test"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		tools, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		listed := false
		for _, tool := range tools.Tools {
			listed = listed || tool.Name == "tunnel_open"
		}
		if listed != withAttach {
			t.Errorf("with tunnel_attach %v: tunnel_open listed %v", withAttach, listed)
		}
		if withAttach {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			port := ln.Addr().(*net.TCPAddr).Port
			_ = ln.Close()
			res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "tunnel_open", Arguments: map[string]any{"port": port}})
			if err != nil {
				t.Fatal(err)
			}
			if got := contentText(res); !res.IsError || !strings.Contains(got, "nothing is listening on localhost:") {
				t.Errorf("tunnel_open on a closed port: error %v, %q", res.IsError, got)
			}
		}
		_ = cs.Close()
		if err := <-done; err != nil {
			t.Logf("bridge returned: %v", err)
		}
		cancel()
		hs.Close()
	}
}
