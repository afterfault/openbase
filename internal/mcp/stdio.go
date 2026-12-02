// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/version"
)

// BridgeOptions configure Bridge.
type BridgeOptions struct {
	BaseURL string // OpenBase server, like https://openbase.example.com
	APIKey  string
	Local   sdk.Transport // default stdio
	Logger  *slog.Logger
	// Exit, when set, is the home exit every session_create uses unless
	// the call names its own exit or proxies.
	Exit string
	// Profile, when set, is the tool profile to ask for (full or browse).
	Profile string
}

type keyTransport struct {
	key   string
	label func() string // the owner label sent in ClientHeader; nil sends none
	base  http.RoundTripper
}

func (t keyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+t.key)
	if t.label != nil {
		if l := t.label(); l != "" {
			r.Header.Set(ClientHeader, l)
		}
	}
	return t.base.RoundTrip(r)
}

// bridge forwards one local MCP client to the remote server.
type bridge struct {
	o      BridgeOptions
	client *sdk.Client

	// id labels this process: the server keeps the sessions a client starts
	// apart from other clients' by the client's name and this id. owner is
	// the label, set once the local client has connected; it is read without
	// mu because requests go out while mu is held.
	id    string
	owner atomic.Pointer[string]

	mu     sync.Mutex
	remote *sdk.ClientSession
	local  *sdk.ServerSession
	// srv serves the remote tools locally; tools names the ones it has.
	srv   *sdk.Server
	tools map[string]bool
}

// label is the owner label for the server: the local client's name and the
// process id, or "" before the local client has connected.
func (br *bridge) label() string {
	if l := br.owner.Load(); l != nil {
		return *l
	}
	return ""
}

// setOwner sets the owner label from the local client's name.
func (br *bridge) setOwner(local *sdk.ServerSession) {
	if br.owner.Load() != nil || local == nil {
		return
	}
	name := "mcp"
	if ip := local.InitializeParams(); ip != nil && ip.ClientInfo != nil && clientLabel(ip.ClientInfo.Name) != "" {
		name = ip.ClientInfo.Name
	}
	l := clientLabel(name + " #" + br.id)
	br.owner.CompareAndSwap(nil, &l)
}

// Bridge serves the remote OpenBase MCP server's tools on a local transport
// (stdio by default), for clients that only start MCP servers as commands.
// It returns when the local client disconnects.
func Bridge(ctx context.Context, o BridgeOptions) error {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Local == nil {
		o.Local = &sdk.StdioTransport{}
	}
	br := &bridge{o: o, id: rand.Text()[:8], tools: map[string]bool{}}
	br.client = sdk.NewClient(&sdk.Implementation{Name: "openbase-mcp-bridge", Version: version.Version}, &sdk.ClientOptions{
		// The server's tool list changes with the project's settings
		// (evaluate on or off): follow it. Not in the handler itself, which
		// runs while the session reads its messages.
		ToolListChangedHandler: func(context.Context, *sdk.ToolListChangedRequest) {
			go func() {
				if _, err := br.sync(ctx); err != nil && ctx.Err() == nil {
					o.Logger.Warn("could not update the OpenBase tool list", "error", err.Error())
				}
			}()
		},
		ProgressNotificationHandler: func(ctx context.Context, req *sdk.ProgressNotificationClientRequest) {
			br.mu.Lock()
			local := br.local
			br.mu.Unlock()
			if local != nil {
				_ = local.NotifyProgress(ctx, req.Params)
			}
		},
	})
	remote, err := br.connect(ctx)
	if err != nil {
		return err
	}
	defer func() {
		br.mu.Lock()
		if br.remote != nil {
			_ = br.remote.Close()
		}
		br.mu.Unlock()
	}()
	init := remote.InitializeResult()
	instructions := ""
	if init != nil {
		instructions = init.Instructions
	}
	srv := sdk.NewServer(&sdk.Implementation{Name: "openbase", Title: "OpenBase", Version: version.Version}, &sdk.ServerOptions{Instructions: instructions, Logger: o.Logger})
	br.mu.Lock()
	br.srv = srv
	br.mu.Unlock()
	n, err := br.sync(ctx)
	if err != nil {
		return err
	}
	o.Logger.Info("bridging OpenBase MCP", "server", o.BaseURL, "tools", n)
	ss, err := srv.Connect(ctx, o.Local, nil)
	if err != nil {
		return err
	}
	return ss.Wait()
}

// sync makes the local tools the remote server's: it adds the ones the
// server lists and removes the ones it no longer does.
func (br *bridge) sync(ctx context.Context) (int, error) {
	br.mu.Lock()
	remote, srv := br.remote, br.srv
	br.mu.Unlock()
	if srv == nil {
		return 0, nil
	}
	listed := map[string]bool{}
	var tools []*sdk.Tool
	for t, err := range remote.Tools(ctx, nil) {
		if err != nil {
			return 0, fmt.Errorf("list OpenBase tools: %w", err)
		}
		listed[t.Name] = true
		tools = append(tools, t)
	}
	br.mu.Lock()
	var gone []string
	for name := range br.tools {
		if !listed[name] {
			gone = append(gone, name)
		}
	}
	br.tools = listed
	br.mu.Unlock()
	if len(gone) > 0 {
		srv.RemoveTools(gone...)
	}
	for _, t := range tools {
		srv.AddTool(t, br.forward(t.Name))
	}
	return len(tools), nil
}

func (br *bridge) connect(ctx context.Context) (*sdk.ClientSession, error) {
	endpoint := strings.TrimRight(br.o.BaseURL, "/") + "/mcp"
	if br.o.Profile != "" {
		endpoint += "?profile=" + url.QueryEscape(br.o.Profile)
	}
	t := &sdk.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: keyTransport{br.o.APIKey, br.label, http.DefaultTransport}}}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cs, err := br.client.Connect(cctx, t, nil)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", endpoint, err)
	}
	br.mu.Lock()
	br.remote = cs
	br.mu.Unlock()
	return cs, nil
}

func (br *bridge) forward(name string) sdk.ToolHandler {
	return func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		br.mu.Lock()
		br.local = req.Session
		remote := br.remote
		br.mu.Unlock()
		br.setOwner(req.Session)
		p := &sdk.CallToolParams{Name: name, Arguments: req.Params.Arguments}
		if name == "session_create" && br.o.Exit != "" {
			args, err := withDefaultExit(req.Params.Arguments, br.o.Exit)
			if err != nil {
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, nil
			}
			p.Arguments = args
		}
		if tok := req.Params.GetProgressToken(); tok != nil {
			// Forward the token as it arrived. A numeric token decodes as
			// float64, which SetProgressToken rejects with a panic.
			p.Meta = sdk.Meta{"progressToken": tok}
		}
		res, err := remote.CallTool(ctx, p)
		if err != nil && (errors.Is(err, sdk.ErrSessionMissing) || errors.Is(err, sdk.ErrConnectionClosed)) && ctx.Err() == nil {
			// The server restarted or dropped the session: reconnect once.
			// The new connection starts with no current browser session.
			br.o.Logger.Warn("OpenBase MCP session lost; reconnecting", "error", err.Error())
			if remote, err = br.connect(ctx); err == nil {
				res, err = remote.CallTool(ctx, p)
			}
		}
		if err != nil {
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "OpenBase server unreachable: " + err.Error()}}}, nil
		}
		return res, nil
	}
}
