// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The stdio bridge must pass annotations and _meta through, or clients that
// start "openbase mcp" lose parallel reads, retries and up-front loading.
func TestBridgeKeepsHints(t *testing.T) {
	remote := sdk.NewServer(&sdk.Implementation{Name: "remote", Version: "test"}, nil)
	tool := &sdk.Tool{Name: "snapshot", InputSchema: &jsonschema.Schema{Type: "object"}, Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}}
	hint(tool)
	remote.AddTool(tool, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "ok"}}}, nil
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
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(res.Tools) != 1 {
		t.Fatalf("got %d tools", len(res.Tools))
	}
	got := res.Tools[0]
	if got.Annotations == nil || !got.Annotations.ReadOnlyHint || !got.Annotations.IdempotentHint {
		t.Errorf("annotations lost through the bridge: %+v", got.Annotations)
	}
	if got.Meta["anthropic/alwaysLoad"] != true {
		t.Errorf("alwaysLoad lost through the bridge: %v", got.Meta)
	}
	if n, _ := got.Meta["anthropic/maxResultSizeChars"].(float64); n != 100_000 {
		t.Errorf("maxResultSizeChars lost through the bridge: %v", got.Meta)
	}
}
