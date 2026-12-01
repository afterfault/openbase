// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

func toolNames(ctx context.Context, t *testing.T, cs *sdk.ClientSession) []string {
	t.Helper()
	var names []string
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
	}
	return names
}

// asProject makes every request look like it came from project's API key, as
// the HTTP handler's authentication does.
func asProject(id string) sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			if r, ok := req.(*sdk.ListToolsRequest); ok {
				r.Extra = &sdk.RequestExtra{TokenInfo: &auth.TokenInfo{Extra: map[string]any{"project": store.Project{ID: id}}}}
			}
			return next(ctx, method, req)
		}
	}
}

func noop(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
	return &sdk.CallToolResult{}, nil
}

// evaluate is listed only while the project has it on, and a change to the
// setting tells connected clients to list their tools again.
func TestToolListFollowsEvaluateSetting(t *testing.T) {
	var on atomic.Bool
	var reads atomic.Int32
	s := &Server{log: slog.New(slog.DiscardHandler), evaluateOn: func(_ context.Context, project string) (bool, error) {
		reads.Add(1)
		if project != "p1" {
			return false, errors.New("unknown project")
		}
		return on.Load(), nil
	}}
	s.srv = sdk.NewServer(&sdk.Implementation{Name: "openbase", Version: "test"}, nil)
	s.srv.AddReceivingMiddleware(asProject("p1"), s.listTools)
	s.srv.AddTool(&sdk.Tool{Name: "navigate", InputSchema: &jsonschema.Schema{Type: "object"}}, noop)
	s.addEvaluate()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	changed := make(chan struct{}, 4)
	ct, st := sdk.NewInMemoryTransports()
	if _, err := s.srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "client", Version: "test"}, &sdk.ClientOptions{
		ToolListChangedHandler: func(context.Context, *sdk.ToolListChangedRequest) { changed <- struct{}{} },
	}).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()

	if got := toolNames(ctx, t, cs); slices.Contains(got, "evaluate") || !slices.Contains(got, "navigate") {
		t.Fatalf("evaluate off: tools %v", got)
	}
	on.Store(true)
	s.toolsChanged()
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal("no tools/list_changed after the setting changed")
	}
	if got := toolNames(ctx, t, cs); !slices.Contains(got, "evaluate") {
		t.Fatalf("evaluate on: tools %v", got)
	}
	on.Store(false)
	s.toolsChanged()
	<-changed
	if got := toolNames(ctx, t, cs); slices.Contains(got, "evaluate") {
		t.Fatalf("evaluate off again: tools %v", got)
	}
	if reads.Load() == 0 {
		t.Fatal("the setting was never read")
	}
}

// When the setting cannot be read, or the caller has no project, nothing is
// hidden: the evaluate call itself still answers with the reason.
func TestToolListUnfilteredWhenSettingUnknown(t *testing.T) {
	s := &Server{log: slog.New(slog.DiscardHandler), evaluateOn: func(context.Context, string) (bool, error) { return false, errors.New("database down") }}
	if h := s.hiddenTools(t.Context(), "p1"); len(h) != 0 {
		t.Fatalf("hidden %v", h)
	}
	s.evaluateOn = func(context.Context, string) (bool, error) { return false, nil }
	if h := s.hiddenTools(t.Context(), ""); len(h) != 0 {
		t.Fatalf("no project: hidden %v", h)
	}
	if h := s.hiddenTools(t.Context(), "p1"); !h["evaluate"] {
		t.Fatalf("evaluate off: hidden %v", h)
	}
}

func TestCreateRetryingRetriesBrowserStarts(t *testing.T) {
	prev := createBackoff
	createBackoff = time.Millisecond
	t.Cleanup(func() { createBackoff = prev })
	busy := session.StartError{Detail: "agent health check timed out", Retryable: true}

	n := 0
	r, err := createRetrying(t.Context(), func() (store.Session, error) {
		n++
		if n == 1 {
			return store.Session{}, busy
		}
		return store.Session{ID: "s2"}, nil
	})
	if err != nil || r.ID != "s2" || n != 2 {
		t.Fatalf("second create: %v %q after %d creates", err, r.ID, n)
	}

	n = 0
	_, err = createRetrying(t.Context(), func() (store.Session, error) { n++; return store.Session{}, busy })
	var sf startFailed
	if !errors.As(err, &sf) || n != createTries {
		t.Fatalf("all creates fail: %v after %d creates", err, n)
	}
	msg := describe(err)
	for _, want := range []string{"2 creates tried", "agent health check timed out", "call session_create again", "OPENBASE_SESSION_START_TIMEOUT", "OPENBASE_WARM_POOL_SIZE"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q: %s", want, msg)
		}
	}

	// A failure retrying cannot fix is returned at once.
	for _, e := range []error{session.StartError{Detail: "extension failed to load"}, errors.New("concurrency limit reached")} {
		n = 0
		if _, err := createRetrying(t.Context(), func() (store.Session, error) { n++; return store.Session{}, e }); !errors.Is(err, e) || n != 1 {
			t.Errorf("%v: %v after %d creates", e, err, n)
		}
	}
}

// The bridge follows the server's tool list: a tool the server stops listing
// disappears for the local client, and one it lists again comes back.
func TestBridgeFollowsToolListChanges(t *testing.T) {
	remote := sdk.NewServer(&sdk.Implementation{Name: "remote", Version: "test"}, nil)
	schema := &jsonschema.Schema{Type: "object"}
	remote.AddTool(&sdk.Tool{Name: "navigate", InputSchema: schema}, noop)
	remote.AddTool(&sdk.Tool{Name: "evaluate", InputSchema: schema}, noop)
	hs := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return remote }, nil))
	defer hs.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ct, st := sdk.NewInMemoryTransports()
	go func() { _ = Bridge(ctx, BridgeOptions{BaseURL: hs.URL, APIKey: "k", Local: st}) }()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "client", Version: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	waitFor := func(want bool) {
		t.Helper()
		for {
			if got := slices.Contains(toolNames(ctx, t, cs), "evaluate"); got == want {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("evaluate listed should be %v", want)
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	waitFor(true)
	remote.RemoveTools("evaluate")
	waitFor(false)
	if !slices.Contains(toolNames(ctx, t, cs), "navigate") {
		t.Fatal("navigate went missing")
	}
	remote.AddTool(&sdk.Tool{Name: "evaluate", InputSchema: schema}, noop)
	waitFor(true)
}
