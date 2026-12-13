// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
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
	// SetupError, when set, is why the bridge has no settings (no API key,
	// say): it serves only openbase_status, which explains it.
	SetupError error
	// Fallback, when set, is local mode on this machine: it serves the page
	// tools while the server does not answer (OPENBASE_FALLBACK=local).
	Fallback *LocalOptions

	// fallback replaces Fallback in tests.
	fallback fallback
	// lookup replaces the resolver the fallback's address checks use, in
	// tests.
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
}

type keyTransport struct {
	key   string
	label func() string // the owner label sent in ClientHeader; nil sends none
	base  http.RoundTripper
	exit  string // the home exit sent in ExitHeader; "" sends none
}

func (t keyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+t.key)
	if t.label != nil {
		if l := t.label(); l != "" {
			r.Header.Set(ClientHeader, l)
		}
	}
	if t.exit != "" {
		r.Header.Set(ExitHeader, t.exit)
	}
	resp, err := t.base.RoundTrip(r)
	if err == nil {
		recordStatus(r.Context(), resp.StatusCode)
	}
	return resp, err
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

	// stamped is set once a result has said the mode in its text.
	stamped atomic.Bool

	mu     sync.Mutex
	remote *sdk.ClientSession
	local  *sdk.ServerSession
	// srv serves the remote tools locally; tools names the ones it has.
	srv   *sdk.Server
	tools map[string]bool
	// down is why the bridge has no server, nil once it has one.
	down error
	// online serializes goOnline.
	online sync.Mutex

	// ctx lasts as long as the bridge: tunnels that tunnel_open starts run
	// on it. tunnels holds them by local port.
	ctx     context.Context
	tunnels map[int]*bridgeTunnel

	// readOnly are the server's tools marked read-only, safe to send again;
	// props are each listed tool's documented argument names.
	readOnly map[string]bool
	props    map[string]map[string]bool
	// fb serves calls on this machine while the server does not answer
	// (nil: OPENBASE_FALLBACK=off); fail says whether it does now.
	fb   fallback
	fail failState
	// page is the last page the server session loaded through navigate,
	// reopened on this machine at a switch.
	page string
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

// bridgeFirstWait bounds the first attempt to reach the server. MCP clients
// give a server about 30 seconds to start and show only "connection closed"
// when it does not, so the bridge must answer well before that.
var bridgeFirstWait = 8 * time.Second

// bridgeRetry is the longest wait between attempts while the server is
// unreachable.
var bridgeRetry = 15 * time.Second

// statusName is the tool the bridge serves while it has no server: it says
// why and what to fix, and tries again.
const statusName = "openbase_status"

const offlineInstructions = "OpenBase gives you cloud browsers. Its server did not answer when this MCP server started, so only openbase_status is listed: call it for the reason and the fix. The browser tools appear by themselves once the server answers."

// Bridge serves the remote OpenBase MCP server's tools on a local transport
// (stdio by default), for clients that only start MCP servers as commands.
// It always starts: when the server is unreachable, or o.SetupError says the
// bridge has no settings, it serves openbase_status, which explains why,
// and (unless the settings are missing) keeps trying and lists the server's
// tools once it answers. It returns when the local client disconnects.
func Bridge(ctx context.Context, o BridgeOptions) error {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Local == nil {
		o.Local = &sdk.StdioTransport{}
	}
	// The bridge's own goroutines end before it returns.
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	br := newBridge(ctx, o)
	if o.fallback != nil {
		br.fb = o.fallback
	} else if o.Fallback != nil {
		fb, err := newLocalFallback(*o.Fallback)
		if err != nil {
			o.Logger.Warn("no fallback to this machine's browser", "error", err.Error())
		} else {
			br.fb = fb
		}
	}
	if br.fb != nil {
		defer br.fb.close()
	}
	br.client = sdk.NewClient(&sdk.Implementation{Name: "openbase-mcp-bridge", Version: version.Version}, &sdk.ClientOptions{
		// The server lists the live view's tools; appsListing passes them
		// on only to a client that draws views.
		Capabilities: appsClientCaps(),
		// The server's tool list changes with the project's settings
		// (evaluate on or off): follow it. Not in the handler itself, which
		// runs while the session reads its messages.
		ToolListChangedHandler: func(context.Context, *sdk.ToolListChangedRequest) {
			go func() {
				defer logPanic(o.Logger, "tool list update")
				if _, err := br.sync(ctx); err != nil && ctx.Err() == nil {
					o.Logger.Warn("could not update the OpenBase tool list", "error", err.Error())
				}
			}()
		},
		ProgressNotificationHandler: func(ctx context.Context, req *sdk.ProgressNotificationClientRequest) {
			defer logPanic(o.Logger, "progress notification")
			br.mu.Lock()
			local := br.local
			br.mu.Unlock()
			if local != nil {
				_ = local.NotifyProgress(ctx, req.Params)
			}
		},
	})
	defer func() {
		br.mu.Lock()
		if br.remote != nil {
			_ = br.remote.Close()
		}
		br.mu.Unlock()
	}()
	down := o.SetupError
	instructions := offlineInstructions
	if down == nil {
		cctx, cancel := context.WithTimeout(ctx, bridgeFirstWait)
		remote, err := br.connect(cctx)
		cancel()
		if err != nil {
			down = err
		} else if init := remote.InitializeResult(); init != nil {
			instructions = init.Instructions
		}
	}
	// A server that does not answer as the bridge starts: this machine's
	// browser serves the page tools until it does.
	local := down != nil && o.SetupError == nil && br.canFallBack() == nil
	if local {
		instructions = localInstructions + fmt.Sprintf(" The OpenBase server at %s did not answer as this MCP server started, so this machine's browser serves the tools; the bridge goes back to the server at a session_create once it answers.", o.BaseURL)
	}
	srv := sdk.NewServer(&sdk.Implementation{Name: "openbase", Title: "OpenBase", Version: version.Version}, &sdk.ServerOptions{Instructions: instructions, Logger: o.Logger})
	srv.AddReceivingMiddleware(recovering(o.Logger), appsListing, br.unlisted)
	addApps(srv)
	br.mu.Lock()
	br.srv = srv
	br.mu.Unlock()
	if down == nil {
		// MCP clients give up on a server that has not answered initialize
		// within about 30 seconds: a server slow to list its tools counts
		// as down, and the retry lists them once it answers.
		sctx, cancel := context.WithTimeout(ctx, bridgeFirstWait)
		n, err := br.sync(sctx)
		cancel()
		if err != nil {
			down = err
		} else {
			o.Logger.Info("bridging OpenBase MCP", "server", o.BaseURL, "tools", n)
		}
	}
	if down != nil {
		br.mu.Lock()
		br.down = down
		br.mu.Unlock()
		sdk.AddTool(srv, statusTool(), br.status)
		if o.SetupError != nil {
			o.Logger.Error("OpenBase is not set up; serving openbase_status", "error", down.Error())
		} else {
			o.Logger.Warn("OpenBase server unreachable; serving openbase_status and retrying", "server", o.BaseURL, "error", down.Error())
			if local || br.canFallBack() == nil {
				for _, t := range br.fb.tools() {
					br.mu.Lock()
					br.props[t.Name] = schemaProps(t.InputSchema)
					br.mu.Unlock()
					srv.AddTool(t, br.forward(t.Name))
				}
				br.switchLocal(fmt.Sprintf("the OpenBase server at %s did not answer as this MCP server started (%s)", o.BaseURL, short(down)))
				br.mu.Lock()
				br.fail.startup = true
				br.mu.Unlock()
			}
			wg.Go(func() { br.retry(ctx) })
		}
	}
	ss, err := srv.Connect(ctx, o.Local, nil)
	if err != nil {
		return err
	}
	return ss.Wait()
}

// newBridge is a bridge with nothing connected yet.
func newBridge(ctx context.Context, o BridgeOptions) *bridge {
	return &bridge{o: o, id: rand.Text()[:8], tools: map[string]bool{}, ctx: ctx, tunnels: map[int]*bridgeTunnel{},
		readOnly: map[string]bool{}, props: map[string]map[string]bool{}}
}

func statusTool() *sdk.Tool {
	return &sdk.Tool{
		Name:        statusName,
		Title:       "OpenBase status",
		Description: "Says why the OpenBase browser tools are not listed (the server this connects to, the error, what to fix) and tries to connect again now. The browser tools appear by themselves once the server answers.",
	}
}

// status answers openbase_status: it tries the server once more.
func (br *bridge) status(ctx context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
	if br.o.SetupError != nil {
		return toolText(true, setupHelp(br.o.SetupError)), nil, nil
	}
	if err := br.goOnline(ctx); err != nil {
		return toolText(true, br.explain(err)), nil, nil
	}
	br.mu.Lock()
	n := len(br.tools)
	br.mu.Unlock()
	return toolText(false, fmt.Sprintf("Connected to the OpenBase server at %s: its %d browser tools are listed now.", br.o.BaseURL, n)), nil, nil
}

// retry tries the server until it answers, waiting 2 s, then 4 s, and so
// on up to bridgeRetry.
func (br *bridge) retry(ctx context.Context) {
	defer logPanic(br.o.Logger, "server retry")
	wait := 2 * time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(min(wait, bridgeRetry)):
		}
		if br.goOnline(ctx) == nil {
			return
		}
		wait *= 2
	}
}

// goOnline connects to the server and lists its tools in place of
// openbase_status. It does nothing when the bridge is already connected.
func (br *bridge) goOnline(ctx context.Context) error {
	br.online.Lock()
	defer br.online.Unlock()
	br.mu.Lock()
	down := br.down
	br.mu.Unlock()
	if down == nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, bridgeFirstWait)
	defer cancel()
	_, err := br.connect(cctx)
	if err == nil {
		_, err = br.sync(cctx)
	}
	br.mu.Lock()
	br.down = err
	srv := br.srv
	br.mu.Unlock()
	if err != nil {
		return err
	}
	srv.RemoveTools(statusName)
	br.o.Logger.Warn("connected to the OpenBase server", "server", br.o.BaseURL)
	return nil
}

// explain turns a failure to reach the server into what to do about it.
func (br *bridge) explain(err error) string {
	s := err.Error()
	fix := "Nothing answered there: start the server (openbase up), or the tunnel or VPN that reaches it, and check OPENBASE_URL in this MCP server's settings."
	switch l := strings.ToLower(s); {
	case statusCode(l, "401") || strings.Contains(l, "unauthorized"):
		fix = "The server refused the API key: set OPENBASE_API_KEY in this MCP server's settings to a key of that server (openbase up saves one on the machine that runs it)."
	case statusCode(l, "403") || strings.Contains(l, "forbidden"):
		fix = "The server refused this key for MCP: use a key of a project that may use the MCP tools."
	}
	return fmt.Sprintf("The OpenBase server at %s is not reachable: %s\n%s\nThe bridge keeps trying (every %s at most) and lists the browser tools as soon as the server answers; call openbase_status again to check now.", br.o.BaseURL, s, fix, bridgeRetry)
}

// statusCode reports whether s holds code as a number of its own, so a port
// or an address that contains the digits (127.0.0.1:40371) is not read as
// the status.
func statusCode(s, code string) bool {
	for i := strings.Index(s, code); i >= 0; {
		end := i + len(code)
		if (i == 0 || !isDigit(s[i-1])) && (end == len(s) || !isDigit(s[end])) {
			return true
		}
		j := strings.Index(s[i+1:], code)
		if j < 0 {
			return false
		}
		i += 1 + j
	}
	return false
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// setupHelp explains settings the bridge cannot start without.
func setupHelp(err error) string {
	return fmt.Sprintf("OpenBase is not set up for this MCP server: %v\nMCP clients pass OPENBASE_URL and OPENBASE_API_KEY in the server's settings; for Claude Code: claude mcp add openbase -e OPENBASE_URL=<url> -e OPENBASE_API_KEY=<key> -- openbase mcp. Or run openbase up on this machine: the bridge then uses the key it saves. Restart the MCP server after fixing it.", err)
}

// sync makes the local tools the remote server's: it adds the ones the
// server lists and removes the ones it no longer does.
func (br *bridge) sync(ctx context.Context) (int, error) {
	br.mu.Lock()
	remote, srv := br.remote, br.srv
	br.mu.Unlock()
	if srv == nil || remote == nil {
		return 0, nil
	}
	listed := map[string]bool{}
	readOnly := map[string]bool{}
	props := map[string]map[string]bool{}
	var tools []*sdk.Tool
	for t, err := range remote.Tools(ctx, nil) {
		if err != nil {
			return 0, fmt.Errorf("list OpenBase tools: %w", err)
		}
		listed[t.Name] = true
		readOnly[t.Name] = t.Annotations != nil && t.Annotations.ReadOnlyHint
		props[t.Name] = schemaProps(t.InputSchema)
		tools = append(tools, t)
	}
	br.mu.Lock()
	br.readOnly = readOnly
	for name, p := range props {
		br.props[name] = p
	}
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
	t := &sdk.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: keyTransport{key: br.o.APIKey, label: br.label, base: http.DefaultTransport, exit: br.o.Exit}}}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cctx, st := withStatus(cctx)
	cs, err := br.client.Connect(cctx, t, nil)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", endpoint, answer(err, st))
	}
	br.mu.Lock()
	old := br.remote
	br.remote = cs
	br.mu.Unlock()
	if old != nil {
		// A connection that failed: let go of its stream.
		go func() { _ = old.Close() }()
	}
	return cs, nil
}

// unlisted sends a call to a tool the bridge does not list, such as one
// its profile leaves out, to the server, which answers it by name (or says
// the tool does not exist).
func (br *bridge) unlisted(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		cr, ok := req.(*sdk.CallToolRequest)
		if method != "tools/call" || !ok || cr.Params == nil {
			return next(ctx, method, req)
		}
		name := cr.Params.Name
		br.mu.Lock()
		listed := br.tools[name]
		br.mu.Unlock()
		if listed || name == statusName || name == tunnelOpenName {
			return next(ctx, method, req)
		}
		return br.forward(name)(ctx, cr)
	}
}

func (br *bridge) forward(name string) sdk.ToolHandler {
	return func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		br.mu.Lock()
		br.local = req.Session
		on := br.fail.on
		props := br.props[name]
		br.mu.Unlock()
		br.setOwner(req.Session)
		args := normalizeArgs(props, name, req.Params.Arguments)
		if on && br.leaveStartupFallback() {
			on = false
		}
		if on {
			if name != "session_create" {
				return br.serveLocal(ctx, req, name, args), nil
			}
			// A new session is where the bridge may go back to the server.
			note, ok := br.switchBack(ctx)
			if !ok {
				return br.serveLocal(ctx, req, name, args), nil
			}
			return noteFirst(br.remoteCall(ctx, req, name, args), note), nil
		}
		return br.remoteCall(ctx, req, name, args), nil
	}
}

// remoteLine is the last line of a result the server served.
func (br *bridge) remoteLine() string {
	return "mode: remote (OpenBase server at " + br.o.BaseURL + ")"
}

// stampRemote marks a result the server served. A bridge serves from the
// server unless it switched to this machine's browser: the line naming the
// server is on the first such result (again after a switch back) and on
// errors; every result carries _meta.openbase.mode.
func (br *bridge) stampRemote(res *sdk.CallToolResult) *sdk.CallToolResult {
	line := ""
	if (res != nil && res.IsError) || br.stamped.CompareAndSwap(false, true) {
		line = br.remoteLine()
	}
	return stamp(res, ModeRemote, line)
}

// remoteCall serves a call on the server. When the server stops answering
// it serves the call on this machine's browser, if that is safe, and the
// following calls too (failover.go).
func (br *bridge) remoteCall(ctx context.Context, req *sdk.CallToolRequest, name string, args json.RawMessage) *sdk.CallToolResult {
	p, err := br.params(req, name, args)
	if err != nil {
		return toolText(true, err.Error())
	}
	br.mu.Lock()
	remote := br.remote
	br.mu.Unlock()
	res, err := br.callRemote(ctx, remote, p)
	if err != nil {
		var unknown *outcomeUnknown
		gone := errors.As(err, &unknown)
		if !gone && !unreachable(ctx, err) {
			return br.stampRemote(toolText(true, "OpenBase server error: "+err.Error()))
		}
		if gone && unknown.back {
			// The server answers again: the call may have run there.
			return br.stampRemote(toolText(true, unknown.Error()))
		}
		fbErr := br.canFallBack()
		if fbErr != nil || ctx.Err() != nil {
			msg := "OpenBase server unreachable: " + err.Error()
			if fbErr != nil {
				msg += " (not served on this machine instead: " + fbErr.Error() + ")"
			}
			return br.stampRemote(toolText(true, msg))
		}
		br.switchLocal(fmt.Sprintf("the OpenBase server at %s did not answer for %s (%v)", br.o.BaseURL, failoverWait, short(err)))
		if gone && name != "session_create" {
			// It may have run on the server: it does not run again here.
			br.mu.Lock()
			note := ""
			if !br.fail.told {
				br.fail.told = true
				note = br.switchNote(br.fail.why)
			}
			br.mu.Unlock()
			return stamp(toolText(true, joinLines(note, unknown.Error())), ModeLocal, localModeLine)
		}
		return br.serveLocal(ctx, req, name, args)
	}
	if name == "navigate" && br.exitDown(res) && br.canFallBack() == nil {
		var in struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(args, &in)
		if why := br.refusedHere(ctx, in.URL, true); why != "" {
			// What the exit would refuse, its network does not load either.
			res.Content = append(res.Content, &sdk.TextContent{Text: "\nNot opened on this machine's browser instead: " + why + "."})
			return br.stampRemote(res)
		}
		br.switchLocal(fmt.Sprintf("the home exit %q is offline (the page failed with %s), and this machine is that exit's network", br.o.Exit, exitErrName(res)))
		br.mu.Lock()
		br.fail.exit = true
		br.mu.Unlock()
		return br.serveLocal(ctx, req, name, args)
	}
	br.observe(name, args, res)
	personLink(ctx, br.o.BaseURL, name, res)
	return br.stampRemote(res)
}

// params are the server's arguments for a call: the bridge's home exit for
// session_create, without what only local mode reads, and the progress token.
func (br *bridge) params(req *sdk.CallToolRequest, name string, args json.RawMessage) (*sdk.CallToolParams, error) {
	args = serverArgs(args)
	p := &sdk.CallToolParams{Name: name, Arguments: args}
	if name == "session_create" && br.o.Exit != "" {
		a, err := withDefaultExit(args, br.o.Exit)
		if err != nil {
			return nil, err
		}
		p.Arguments = a
	}
	if tok := req.Params.GetProgressToken(); tok != nil {
		// Forward the token as it arrived. A numeric token decodes as
		// float64, which SetProgressToken rejects with a panic.
		p.Meta = sdk.Meta{"progressToken": tok}
	}
	return p, nil
}

// serverArgs drops what only local mode reads: session_create's where, and
// the local session id, which a call can still carry after the bridge went
// back to the server (the server's current session serves it).
func serverArgs(args json.RawMessage) json.RawMessage {
	var in map[string]json.RawMessage
	if json.Unmarshal(args, &in) != nil || in == nil {
		return args
	}
	_, where := in["where"]
	local := string(in["sessionId"]) == `"`+localSessionID+`"`
	if !where && !local {
		return args
	}
	delete(in, "where")
	if local {
		delete(in, "sessionId")
	}
	out, err := json.Marshal(in)
	if err != nil {
		return args
	}
	return out
}

// observe keeps the page the server session is on, to reopen at a switch.
func (br *bridge) observe(name string, args json.RawMessage, res *sdk.CallToolResult) {
	if res == nil || res.IsError {
		return
	}
	br.mu.Lock()
	defer br.mu.Unlock()
	switch name {
	case "navigate":
		if u := plainURL(args); u != "" {
			br.page = u
		}
	case "session_create", "session_release":
		br.page = ""
	}
}

// callRemote calls a tool on the server, connecting first when remote is
// nil. When the server does not answer, it tries again for up to
// failoverWait: the call is sent again only when it cannot have run (it
// never left this machine, or the server had dropped the MCP session) or
// only reads (failover.go). A new connection starts with no current browser
// session.
func (br *bridge) callRemote(ctx context.Context, remote *sdk.ClientSession, p *sdk.CallToolParams) (*sdk.CallToolResult, error) {
	args, _ := json.Marshal(p.Arguments)
	if raw, ok := p.Arguments.(json.RawMessage); ok {
		args = raw
	}
	if remote == nil {
		cctx, cancel := context.WithTimeout(ctx, bridgeFirstWait)
		var err error
		remote, err = br.connect(cctx)
		cancel()
		if err != nil {
			if !unreachable(ctx, err) {
				return nil, err
			}
			return br.retryRemote(ctx, nil, p, args, false, err)
		}
	}
	res, ran, err := sendTool(ctx, remote, p)
	if err == nil || !unreachable(ctx, err) {
		return res, err
	}
	br.o.Logger.Warn("OpenBase server did not answer a call; retrying", "tool", p.Name, "sent", ran, "error", err.Error())
	return br.retryRemote(ctx, remote, p, args, ran, err)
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
