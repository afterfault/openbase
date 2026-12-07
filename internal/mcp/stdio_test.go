// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"errors"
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

// listNames returns the names of the tools the bridge lists.
func listNames(ctx context.Context, t *testing.T, cs *sdk.ClientSession) []string {
	t.Helper()
	var names []string
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			t.Fatalf("list tools: %v", err)
		}
		names = append(names, tool.Name)
	}
	return names
}

func callText(ctx context.Context, t *testing.T, cs *sdk.ClientSession, name string) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	return contentText(res), res.IsError
}

// startBridge runs a bridge on in-memory transports and connects a client.
func startBridge(ctx context.Context, t *testing.T, o BridgeOptions) *sdk.ClientSession {
	t.Helper()
	ct, st := sdk.NewInMemoryTransports()
	o.Local = st
	if o.lookup == nil {
		o.lookup = testLookup
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = Bridge(ctx, o)
	}()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "client", Version: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	// The bridge and its goroutines end before the test's other cleanups
	// (fastFailover's) run.
	t.Cleanup(func() {
		_ = cs.Close()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("the bridge did not return after its client closed")
		}
	})
	return cs
}

// A bridge whose server is down still starts, says why through
// openbase_status, and lists the server's tools once it answers. MCP
// clients show only "connection closed" for a server that exits.
func TestBridgeStartsWithoutServer(t *testing.T) {
	oldWait, oldRetry := bridgeFirstWait, bridgeRetry
	bridgeFirstWait, bridgeRetry = 2*time.Second, 300*time.Millisecond
	t.Cleanup(func() { bridgeFirstWait, bridgeRetry = oldWait, oldRetry })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // nothing listens until the server starts below

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	started := time.Now()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + addr, APIKey: "k"})
	if d := time.Since(started); d > 10*time.Second {
		t.Fatalf("bridge took %s to answer; MCP clients give up near 30 s", d)
	}
	if got := listNames(ctx, t, cs); len(got) != 1 || got[0] != statusName {
		t.Fatalf("tools without a server = %v, want only %s", got, statusName)
	}
	text, isErr := callText(ctx, t, cs, statusName)
	if !isErr || !strings.Contains(text, "http://"+addr) || !strings.Contains(text, "openbase up") {
		t.Fatalf("openbase_status without a server = %v %q", isErr, text)
	}

	remote := sdk.NewServer(&sdk.Implementation{Name: "remote", Version: "test"}, nil)
	remote.AddTool(&sdk.Tool{Name: "echo", InputSchema: &jsonschema.Schema{Type: "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "ok"}}}, nil
	})
	l2, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listen again on %s: %v", addr, err)
	}
	hs := httptest.NewUnstartedServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return remote }, nil))
	hs.Listener = l2
	hs.Start()
	// The bridge keeps a stream open to the server: drop it, or Close waits.
	defer func() { hs.CloseClientConnections(); hs.Close() }()

	deadline := time.Now().Add(20 * time.Second)
	for {
		got := listNames(ctx, t, cs)
		if len(got) == 1 && got[0] == "echo" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tools after the server started = %v, want [echo]", got)
		}
		time.Sleep(200 * time.Millisecond)
	}
	// The first result ends with the mode that served it; later ones carry
	// it in _meta only, so every call does not repeat the same line.
	if text, isErr := callText(ctx, t, cs, "echo"); isErr || text != "ok mode: remote (OpenBase server at http://"+addr+")" {
		t.Fatalf("echo through the bridge = %v %q", isErr, text)
	}
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "echo", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if text := contentText(res); res.IsError || text != "ok" {
		t.Fatalf("second echo through the bridge = %v %q, want ok", res.IsError, text)
	}
	if m, _ := res.Meta[modeMetaKey].(map[string]any); m["mode"] != ModeRemote {
		t.Fatalf("second echo _meta = %v, want mode remote", res.Meta)
	}
}

// A key the server refuses is named as the problem.
func TestBridgeRefusedKey(t *testing.T) {
	oldWait := bridgeFirstWait
	bridgeFirstWait = 2 * time.Second
	t.Cleanup(func() { bridgeFirstWait = oldWait })
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "invalid API key", http.StatusUnauthorized)
	}))
	defer hs.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: hs.URL, APIKey: "wrong"})
	text, isErr := callText(ctx, t, cs, statusName)
	if !isErr || !strings.Contains(text, "refused the API key") {
		t.Fatalf("openbase_status with a refused key = %v %q", isErr, text)
	}
}

// Without settings the bridge starts and says how to set it up.
func TestBridgeSetupError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{SetupError: errors.New("OPENBASE_API_KEY is not set here")})
	if got := listNames(ctx, t, cs); len(got) != 1 || got[0] != statusName {
		t.Fatalf("tools without settings = %v, want only %s", got, statusName)
	}
	text, isErr := callText(ctx, t, cs, statusName)
	if !isErr || !strings.Contains(text, "OPENBASE_API_KEY is not set here") || !strings.Contains(text, "claude mcp add openbase") {
		t.Fatalf("openbase_status without settings = %v %q", isErr, text)
	}
}

func TestStatusCode(t *testing.T) {
	for s, want := range map[string]bool{
		"unexpected status 403": true,
		"403 forbidden":         true,
		"(403)":                 true,
		"dial tcp 127.0.0.1:40371: connect: connection refused": false,
		"post http://10.4.0.3:14030/mcp: connection refused":    false,
		"": false,
	} {
		if got := statusCode(s, "403"); got != want {
			t.Errorf("statusCode(%q) = %v, want %v", s, got, want)
		}
	}
}

// A tool the server leaves out of its list (one the profile does not list)
// still answers through the bridge when called by name.
func TestBridgeForwardsUnlistedTools(t *testing.T) {
	remote := sdk.NewServer(&sdk.Implementation{Name: "remote", Version: "test"}, nil)
	for _, name := range []string{"navigate", "session_create"} {
		remote.AddTool(&sdk.Tool{Name: name, InputSchema: &jsonschema.Schema{Type: "object"}}, func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "served " + req.Params.Name}}}, nil
		})
	}
	remote.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			res, err := next(ctx, method, req)
			if list, ok := res.(*sdk.ListToolsResult); ok && err == nil {
				out := *list
				out.Tools = nil
				for _, tool := range list.Tools {
					if tool.Name != "session_create" {
						out.Tools = append(out.Tools, tool)
					}
				}
				return &out, nil
			}
			return res, err
		}
	})
	hs := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return remote }, nil))
	defer hs.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ct, st := sdk.NewInMemoryTransports()
	go func() { _ = Bridge(ctx, BridgeOptions{BaseURL: hs.URL, APIKey: "k", Local: st}) }()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "client", Version: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = cs.Close() }()
	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if tool.Name == "session_create" {
			t.Fatal("the bridge lists a tool the server left out")
		}
	}
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "session_create", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("unlisted call: %v %+v", err, res)
	}
	if text := res.Content[0].(*sdk.TextContent).Text; !strings.Contains(text, "served session_create") {
		t.Fatalf("unlisted call answered %q", text)
	}
}
