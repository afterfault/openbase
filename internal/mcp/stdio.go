// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/tunnel"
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

	// ctx lasts as long as the bridge: tunnels that tunnel_open starts run
	// on it. tunnels holds them by local port.
	ctx     context.Context
	tunnels map[int]*bridgeTunnel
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
	br := &bridge{o: o, id: rand.Text()[:8], tools: map[string]bool{}, ctx: ctx, tunnels: map[int]*bridgeTunnel{}}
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
	// tunnel_open attaches through the server's tunnel_attach, which the
	// browse profile does not list.
	if listed["tunnel_attach"] {
		sdk.AddTool(srv, tunnelOpenTool(), br.tunnelOpen)
	} else {
		srv.RemoveTools(tunnelOpenName)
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
		res, err := br.callRemote(ctx, remote, p)
		if err != nil {
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "OpenBase server unreachable: " + err.Error()}}}, nil
		}
		return res, nil
	}
}

// callRemote calls a tool on the server, reconnecting once when the server
// restarted or dropped the MCP session. The new connection starts with no
// current browser session.
func (br *bridge) callRemote(ctx context.Context, remote *sdk.ClientSession, p *sdk.CallToolParams) (*sdk.CallToolResult, error) {
	res, err := remote.CallTool(ctx, p)
	if err != nil && (errors.Is(err, sdk.ErrSessionMissing) || errors.Is(err, sdk.ErrConnectionClosed)) && ctx.Err() == nil {
		br.o.Logger.Warn("OpenBase MCP session lost; reconnecting", "error", err.Error())
		if remote, err = br.connect(ctx); err == nil {
			res, err = remote.CallTool(ctx, p)
		}
	}
	return res, err
}

// tunnel_open is the bridge's own tool. The bridge runs on the machine with
// the dev server and holds the API key, so it can open the tunnel itself:
// the agent needs no shell, no CLI and no key to reach localhost.
const tunnelOpenName = "tunnel_open"

// tunnelOpenWait bounds how long tunnel_open waits for the server to
// register a new tunnel.
var tunnelOpenWait = 20 * time.Second

func tunnelOpenTool() *sdk.Tool {
	return &sdk.Tool{Name: tunnelOpenName, Description: "Reach a dev server on this machine from the browser session: opens a tunnel for the port and attaches it to the current session (or sessionId); then open http://localhost:<port> in the session. Start the dev server first. The tunnel stays open until this MCP server stops; calling again for the same port reuses it."}
}

type tunnelOpenIn struct {
	Port      int    `json:"port" jsonschema:"the port the dev server listens on, on this machine"`
	SessionID string `json:"sessionId,omitempty" jsonschema:"session to attach to; default the current session"`
	Force     bool   `json:"force,omitempty" jsonschema:"attach to a session another client started"`
}

// bridgeTunnel is a tunnel that tunnel_open started.
type bridgeTunnel struct {
	log  *slog.Logger
	open chan struct{} // closed when the server first registers it
	once sync.Once
	done chan struct{} // closed when tunnel.Run returns; err is then set
	err  error

	mu sync.Mutex
	id string // the server's id, updated on every (re)registration
}

var tunnelOpenLine = regexp.MustCompile(`^Tunnel (\S+) open:`)

// Write reads tunnel.Run's status lines.
func (t *bridgeTunnel) Write(p []byte) (int, error) {
	for line := range strings.SplitSeq(strings.TrimSpace(string(p)), "\n") {
		if line == "" {
			continue
		}
		t.log.Info("tunnel_open: " + line)
		if m := tunnelOpenLine.FindStringSubmatch(line); m != nil {
			t.mu.Lock()
			t.id = m[1]
			t.mu.Unlock()
			t.once.Do(func() { close(t.open) })
		}
	}
	return len(p), nil
}

func (br *bridge) tunnelOpen(ctx context.Context, req *sdk.CallToolRequest, in tunnelOpenIn) (*sdk.CallToolResult, any, error) {
	br.mu.Lock()
	br.local = req.Session
	remote := br.remote
	br.mu.Unlock()
	br.setOwner(req.Session)
	if in.Port < 1 || in.Port > 65535 {
		return toolText(true, "port must be between 1 and 65535"), nil, nil
	}
	if !listening(ctx, in.Port) {
		return toolText(true, fmt.Sprintf("nothing is listening on localhost:%d on this machine: start the dev server, then call tunnel_open again", in.Port)), nil, nil
	}
	id, err := br.tunnelFor(ctx, in.Port)
	if err != nil {
		return toolText(true, fmt.Sprintf("could not open a tunnel for localhost:%d: %v", in.Port, err)), nil, nil
	}
	args := map[string]any{"tunnelId": id}
	if in.SessionID != "" {
		args["sessionId"] = in.SessionID
	}
	if in.Force {
		args["force"] = true
	}
	res, err := br.callRemote(ctx, remote, &sdk.CallToolParams{Name: "tunnel_attach", Arguments: args})
	if err != nil {
		return toolText(true, "OpenBase server unreachable: "+err.Error()), nil, nil
	}
	if res.IsError {
		return toolText(true, fmt.Sprintf("tunnel %s is open for localhost:%d but not attached: %s. Start a session with session_create, then call tunnel_open again.", id, in.Port, contentText(res))), nil, nil
	}
	return toolText(false, fmt.Sprintf("localhost:%d on this machine is tunnelled; %s", in.Port, contentText(res))), nil, nil
}

// tunnelFor returns the id of this bridge's tunnel for port, opening one
// when there is none or the last one stopped.
func (br *bridge) tunnelFor(ctx context.Context, port int) (string, error) {
	br.mu.Lock()
	t := br.tunnels[port]
	if t != nil {
		select {
		case <-t.done:
			t = nil
		default:
		}
	}
	if t == nil {
		t = &bridgeTunnel{log: br.o.Logger, open: make(chan struct{}), done: make(chan struct{})}
		br.tunnels[port] = t
		go func() {
			t.err = tunnel.Run(br.ctx, tunnel.ClientOptions{BaseURL: br.o.BaseURL, APIKey: br.o.APIKey, Port: port, Out: t})
			close(t.done)
		}()
	}
	br.mu.Unlock()
	select {
	case <-t.open:
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.id, nil
	case <-t.done:
		if t.err == nil {
			return "", errors.New("the tunnel closed")
		}
		return "", t.err
	case <-time.After(tunnelOpenWait):
		return "", fmt.Errorf("the server did not register it within %s", tunnelOpenWait)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// listening reports whether a server accepts connections on port, on
// 127.0.0.1 or ::1 (some dev servers bind only one of them, as the tunnel
// client also allows for).
func listening(ctx context.Context, port int) bool {
	d := net.Dialer{Timeout: 2 * time.Second}
	for _, h := range []string{"127.0.0.1", "::1"} {
		c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(h, strconv.Itoa(port)))
		if err == nil {
			_ = c.Close()
			return true
		}
	}
	return false
}

func toolText(isError bool, text string) *sdk.CallToolResult {
	return &sdk.CallToolResult{IsError: isError, Content: []sdk.Content{&sdk.TextContent{Text: text}}}
}

// contentText joins a result's text parts.
func contentText(res *sdk.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, " ")
}
