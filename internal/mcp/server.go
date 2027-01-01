// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package mcp serves OpenBase to coding agents over the Model Context
// Protocol: browser control by accessibility refs, page checks, visual
// baselines, recordings, human handoff, test inboxes, tunnels and eval runs.
package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/api"
	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/compile"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/inbox"
	"github.com/afterfault/openbase/internal/keys"
	"github.com/afterfault/openbase/internal/secret"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/tunnel"
	"github.com/afterfault/openbase/internal/version"
)

// Deps are the control-plane parts the MCP server drives.
type Deps struct {
	Config   config.Config
	DB       *store.Store
	Sessions *session.Service
	Blobs    blob.Store
	API      *api.API
	Tunnels  *tunnel.Registry // nil disables the tunnel tools
	Inbox    *inbox.Service   // nil disables the inbox tools
	// Exits says which home exits are connected; nil leaves an exit's
	// navigation errors without its state (exitreach.go).
	Exits ExitLinks
	// Compile compiles runs and runs compiled functions; nil disables
	// its tools.
	Compile *compile.Service
	// Driver, when set, is the browser driver to share (compile uses the
	// same connections).
	Driver *browser.Driver
	// Assistants authenticates the access tokens of the assistant sign-in;
	// nil accepts API keys only.
	Assistants Assistants
	Logger     *slog.Logger
}

// Assistants is the sign-in hosted assistants connect with (oauth.Server).
type Assistants interface {
	// Authenticate returns the project and grant of an access token.
	Authenticate(ctx context.Context, token string) (store.Project, string, error)
	// Challenge is the WWW-Authenticate value that starts a sign-in.
	Challenge(r *http.Request) string
}

// Server is the OpenBase MCP server.
type Server struct {
	d      Deps
	log    *slog.Logger
	driver *browser.Driver
	srv    *sdk.Server

	mu    sync.Mutex
	conns map[string]*conn  // cached state by Mcp-Session-Id
	urls  map[string]string // session id: the page it was last on

	// atlasLast is when each session last loaded a page of each origin, and
	// atlasNoted which MCP connections had each origin's atlas note (atlas.go).
	atlasLast  map[string]time.Time
	atlasNoted map[string]bool

	stop context.CancelFunc
	done chan struct{}

	// evaluateOn reads whether a project has evaluate on; tests replace it.
	evaluateOn func(ctx context.Context, project string) (bool, error)
	// sessionExit and exitByName, when set, replace Sessions.SessionExit
	// and DB.ExitByName (tests).
	sessionExit func(ctx context.Context, sessionID string) (string, error)
	exitByName  func(ctx context.Context, projectID, name string) (store.Exit, error)

	// local, when set, serves the tools on this machine's browser (openbase
	// mcp in local mode): add hands it each tool instead of registering it.
	local *localSide

	// props are each tool's documented argument names (aliases.go); s.mu.
	props map[string]map[string]bool

	// live is the in-conversation live view's state (apps_server.go).
	live serverLive
}

// conn is the state of one MCP connection: its current browser session and
// the eval run its tool calls are recorded into. The state lives in Postgres
// (store.MCPSession), so whichever replica gets a client's next request
// carries on; conn is this replica's copy. Changes are written through, and
// a request refreshes the copy when the stored version is newer.
type conn struct {
	mu      sync.Mutex
	id      string // Mcp-Session-Id
	version int64  // stored version this copy matches; 0 when stale
	seen    time.Time
	project store.Project
	client  string          // MCP client name and version
	key     string          // API key id
	label   string          // owner label: client name and process or connection id
	session string          // current OpenBase session
	last    string          // the session used most recently, kept after it ends
	owned   map[string]bool // sessions this connection created or chose to use, all in the project
	run     string          // active run, created on the first recorded call
	shots   bool            // screenshot the page after each browser step
	compile bool            // the run records calls for compile with their values (run_start compile:true)
	// tabs are the URLs each session had open after its last browser call,
	// to name them when the session dies.
	tabs map[string][]string
	// held lists, per session, the requests this connection was told are
	// held for a decision, until it reports their outcome (holds.go).
	held map[string][]contract.Action
	// notes are, per session, results of work that finished after its call
	// returned (a held record_flow's video), for the next call (later).
	notes map[string][]string
	// replaced maps an ended or unknown session a call named to the session
	// started in its place, which later calls naming it get (replace).
	replaced map[string]string
	// rec keeps, per session, what recording for compile needs between
	// calls (capture.go). Memory only: typed values are never stored.
	rec map[string]*compile.Recorder
	// annSeen and annNoted are, per session, the newest annotation the
	// client has read and been told about (tabowners.go).
	annSeen, annNoted map[string]int64
}

// saved records the version a write-through change returned. c.mu is held.
// A version other than the next one means another replica changed the
// state too, so the copy is refreshed on the next request.
func (c *conn) saved(v int64, err error) error {
	if err == nil {
		if v == c.version+1 {
			c.version = v
		} else {
			c.version = 0
		}
	}
	return err
}

// load replaces the copy with stored state newer than it. c.mu is held.
func (c *conn) load(m store.MCPSession) {
	if m.Version > c.version {
		c.client, c.key, c.label, c.session, c.run, c.shots, c.compile, c.version = m.Client, m.Key, m.Label, m.Session, m.Run, m.Screenshots, m.Capture, m.Version
		c.owned = make(map[string]bool, len(m.Owned))
		for _, id := range m.Owned {
			c.owned[id] = true
		}
	}
}

// protocolVersions are the MCP versions served. 2026-07-28 drops sessions,
// and the tools keep per-connection state (the current browser session and
// the eval run), so clients negotiate one of these.
var protocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

const instructions = `OpenBase runs real Chromium sessions for you to see, test and prove web UIs.
Start with session_create (it becomes the current session; tools also take sessionId). Read a page once with snapshot: it lists elements with refs like [e42] that click, type, fill, select_option, hover, drag, press, scroll and screenshot accept. After that, each action reports what it changed, with refs, so snapshot again only when you need the whole page; on long pages use snapshot find=<text> or ref=<landmark> instead of raising maxChars. To reach a dev server on your machine, call tunnel_open with its port when it is listed (the openbase mcp bridge serves it on that machine); otherwise run "openbase tunnel <port>" there and call tunnel_attach. Then open http://localhost:<port>.
check_page audits a URL at mobile, tablet and desktop. visual_baseline_save and visual_compare catch visual regressions. record_flow makes an MP4 and GIF of a flow. handoff plus wait_for_human lets a person finish a step (logins, CAPTCHAs).%s verify_run runs a check file (docs/verify.md) at several viewports and saves the proof: video, HAR, trace, screenshots and SHA-256 digests. Every tool call is recorded as a step of an eval run; name the task with run_start and grade it with run_end.`

// serverInstructions are the instructions with the inbox sentence that fits
// the deployment: none without an inbox, and a real address only where the
// inbox domain can receive mail from other sites.
func serverInstructions(d Deps) string {
	inbox := ""
	switch {
	case d.Inbox == nil:
	case realMailDomain(d.Config.InboxDomain):
		inbox = " inbox_create gives a real address for signup emails."
	default:
		inbox = " inbox_create gives a test address under " + d.Config.InboxDomain + ": it gets mail sent to this server's SMTP port (your app under test), not mail from public sites."
	}
	return fmt.Sprintf(instructions, inbox)
}

// realMailDomain reports whether other sites can send mail to the domain: a
// reserved test name (.test, .localhost, .invalid, .example, .local) cannot
// have public mail exchangers.
func realMailDomain(domain string) bool {
	d := strings.TrimSuffix(strings.ToLower(domain), ".")
	for _, tld := range []string{".test", ".localhost", ".invalid", ".example", ".local", ".internal"} {
		if d == strings.TrimPrefix(tld, ".") || strings.HasSuffix(d, tld) {
			return false
		}
	}
	return d != "" && strings.Contains(d, ".")
}

// inboxDescription is inbox_create's description for the inbox domain.
func inboxDescription(domain string) string {
	if realMailDomain(domain) {
		return "Create a fresh email address that receives real mail (for signup and password-reset flows). Read it with inbox_messages."
	}
	return "Create a fresh test email address under " + domain + " (for signup and password-reset flows of an app you run). It receives mail sent to this server's SMTP port, not mail from public sites, which cannot deliver to " + domain + ". Read it with inbox_messages."
}

// New builds the server and its tools.
func New(d Deps) *Server {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	s := &Server{d: d, log: d.Logger, conns: map[string]*conn{}}
	s.evaluateOn = d.DB.MCPEvaluate
	s.driver = d.Driver
	if s.driver == nil {
		s.driver = browser.NewDriver(d.Sessions.BrowserEndpoint, d.Logger)
	}
	if d.Config.WebMCP {
		// Sessions run with Chromium's WebMCP feature; a browser without it
		// gets the polyfill (docs/webmcp.md).
		s.driver.SetWebMCPShim(browser.ShimAuto)
	}
	if d.API != nil {
		s.driver.OnActivity(func(id string, a browser.Activity) { d.API.Publish(id, a.Type, a.Data) })
		// An open activity stream keeps the session's browser watched, so
		// navigations, tabs and dialogs the person causes are reported too.
		d.API.SetWatcher(func(ctx context.Context, id string) {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			_, _ = s.driver.Get(ctx, id)
		})
		// Passkey requests go to a person in control, never to the agent
		// alone (docs/passkeys.md).
		if d.DB != nil {
			s.driver.OnPasskey(func(ctx context.Context, id string) (bool, error) {
				c, err := d.DB.Control(ctx, id)
				return c.Holder == store.HolderHuman, err
			})
		}
		d.API.SetPasskeyRelay(passkeyRelay{s.driver})
	}
	s.register()
	if d.API != nil {
		d.API.OnMCPSettings(func(string) { s.toolsChanged() })
	}
	ctx, stop := context.WithCancel(context.Background())
	s.stop, s.done = stop, make(chan struct{})
	go s.sweepRuns(ctx)
	return s
}

// register builds the MCP server and its tools.
func (s *Server) register() {
	d := s.d
	s.srv = sdk.NewServer(&sdk.Implementation{Name: "openbase", Title: "OpenBase", Version: version.Version}, &sdk.ServerOptions{
		Instructions:              serverInstructions(d),
		Logger:                    d.Logger,
		SupportedProtocolVersions: protocolVersions,
	})
	s.srv.AddReceivingMiddleware(recovering(s.log), appsListing, granting(s.mintGrant), s.listTools, aliasing(s.toolProps))
	s.registerTools()
	addApps(s.srv)
	addAppTools(s.srv, s)
}

// registerTools adds every tool (to the MCP server, or to local mode).
func (s *Server) registerTools() {
	s.sessionTools()
	s.lifetimeTools()
	s.actionTools()
	s.challengeTools()
	s.pageTools()
	s.siteTools()
	s.atlasTools()
	s.queryTool()
	s.devTools()
	s.runTools()
	s.observeTools()
	s.verifyTools()
	s.embedTools()
	s.addAnnotations()
	s.audioTools()
	s.cameraTools()
	s.compileTools()
}

// hiddenTools are the tools a project's settings turn off. They are left out
// of its tools/list, so agents do not spend calls on them; a call by name
// still gets the reason. When the setting cannot be read, nothing is hidden.
func (s *Server) hiddenTools(ctx context.Context, project string) map[string]bool {
	if project == "" {
		return nil
	}
	if on, err := s.evaluateOn(ctx, project); err == nil && !on {
		return map[string]bool{"evaluate": true}
	}
	return nil
}

// listTools answers tools/list with the tools the caller's project can use
// and its profile lists, and gives a browse client its instructions.
func (s *Server) listTools(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		res, err := next(ctx, method, req)
		if err == nil && method == "initialize" {
			return browseInit(res, req), nil
		}
		list, ok := res.(*sdk.ListToolsResult)
		if err != nil || !ok || list == nil {
			return res, err
		}
		profile := profileOf(req)
		var project string
		if x := req.GetExtra(); x != nil && x.TokenInfo != nil {
			p, _ := x.TokenInfo.Extra["project"].(store.Project)
			project = p.ID
		}
		hidden := s.hiddenTools(ctx, project)
		if len(hidden) == 0 && profile != ProfileBrowse && profile != ProfileCore {
			return res, nil
		}
		apps := appsReq(req)
		out := *list
		out.Tools = make([]*sdk.Tool, 0, len(list.Tools))
		for _, t := range list.Tools {
			if !hidden[t.Name] && (inProfile(profile, t.Name) || (apps && appsProfileTools[t.Name])) {
				out.Tools = append(out.Tools, listed(profile, t))
			}
		}
		return &out, nil
	}
}

// toolsChanged tells connected clients to list their tools again, after a
// project setting that hides or shows a tool changed.
func (s *Server) toolsChanged() { s.addEvaluate() }

// Close stops the run sweeper and drops every browser connection.
func (s *Server) Close() {
	s.stop()
	<-s.done
	s.driver.Close()
}

// Runs whose client went away without ending them are swept to "aborted"
// once idle this long. An MCP connection idles out after an hour, ending its
// run, so an older running MCP run has no connection left (the server
// restarted). API clients may pause longer between steps.
const (
	mcpRunIdle   = 2 * time.Hour
	apiRunIdle   = 24 * time.Hour
	runSweepTick = 10 * time.Minute
)

// mcpIdle is how long an MCP connection may go without a request before it
// ends, with its run.
const mcpIdle = time.Hour

// sweepRuns ends abandoned runs and idle MCP connections at startup and then
// periodically.
func (s *Server) sweepRuns(ctx context.Context) {
	defer close(s.done)
	t := time.NewTicker(runSweepTick)
	defer t.Stop()
	for {
		s.expireConns(ctx)
		for source, idle := range map[string]time.Duration{"mcp": mcpRunIdle, "api": apiRunIdle} {
			sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			n, err := s.d.DB.AbandonRuns(sctx, source, time.Now().Add(-idle))
			cancel()
			switch {
			case err != nil && ctx.Err() == nil:
				s.log.Warn("could not sweep abandoned runs; will retry", "source", source, "error", err.Error())
			case n > 0:
				s.log.Info("ended abandoned runs", "source", source, "count", n)
			}
		}
		if days := s.d.Config.RetentionDays; days > 0 {
			sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			if _, err := s.d.DB.ExpireSitePages(sctx, time.Duration(days)*24*time.Hour); err != nil && ctx.Err() == nil {
				s.log.Warn("could not expire remembered pages; will retry", "error", err.Error())
			}
			if _, err := s.d.DB.ExpireCompiledRuns(sctx, time.Duration(days)*24*time.Hour); err != nil && ctx.Err() == nil {
				s.log.Warn("could not expire compiled-function runs; will retry", "error", err.Error())
			}
			cancel()
		}
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		if _, err := s.d.DB.ExpireSiteAtlas(sctx, time.Duration(s.d.Config.RetentionDays)*24*time.Hour); err != nil && ctx.Err() == nil {
			s.log.Warn("could not expire site atlas entries; will retry", "error", err.Error())
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type projectKey struct{}

type keyIDKey struct{}

// profileKey carries the tool profile the client chose (?profile=).
type profileKey struct{}

// rawKeyKey holds the request's project API key, for verify_run, whose
// checks call the REST API as the project.
type rawKeyKey struct{}

// keyID is the ID of the API key the call's request presented.
func (k *call) keyID() string {
	if k.req == nil || k.req.Extra == nil || k.req.Extra.TokenInfo == nil {
		return ""
	}
	id, _ := k.req.Extra.TokenInfo.Extra["key"].(string)
	return id
}

// sessionHeader carries the MCP session ID (Streamable HTTP transport).
const sessionHeader = "Mcp-Session-Id"

type mcpStateKey struct{}

// Handler serves MCP over Streamable HTTP. Requests authenticate with a
// project API key exactly as the REST API does.
//
// The SDK runs stateless: OpenBase issues the Mcp-Session-Id itself at
// initialize and keeps the connection's state in Postgres, so any replica
// serves the next request and a client carries on when the replica it was
// using goes away. A request with an unknown or ended session ID gets 404,
// which tells the client to initialize again. DELETE ends the session and
// its run. Without sessions on the transport there is no standalone GET
// stream (405); progress notifications still reach the client on the
// response of the request they belong to.
func (s *Server) Handler() http.Handler {
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s.srv }, &sdk.StreamableHTTPOptions{
		Logger:    s.log,
		Stateless: true,
		// Every request needs a project API key, which a DNS-rebinding page
		// cannot send, and deployments behind a local reverse proxy see
		// public Host headers on loopback connections.
		DisableLocalhostProtection: true,
		MaxRequestBodyBytes:        maxBody,
	})
	verify := func(_ context.Context, _ string, r *http.Request) (*sdkauth.TokenInfo, error) {
		p, ok := r.Context().Value(projectKey{}).(store.Project)
		if !ok {
			return nil, sdkauth.ErrInvalidToken
		}
		key, _ := r.Context().Value(keyIDKey{}).(string)
		extra := map[string]any{"project": p, "key": key}
		if profile, ok := r.Context().Value(profileKey{}).(string); ok {
			extra["profile"] = profile
		}
		if raw, ok := r.Context().Value(rawKeyKey{}).(secret.Secret); ok {
			extra["rawKey"] = raw
		}
		if state, ok := r.Context().Value(mcpStateKey{}).(*store.MCPSession); ok {
			extra["mcp"] = state
		}
		return &sdkauth.TokenInfo{UserID: p.ID, Expiration: time.Now().Add(time.Hour), Extra: extra}, nil
	}
	guarded := sdkauth.RequireBearerToken(verify, nil)(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, key, assistant, err := s.authenticate(r)
		if err != nil {
			if s.d.Assistants != nil && errors.Is(err, contract.ErrUnauthorized) {
				w.Header().Set("WWW-Authenticate", s.d.Assistants.Challenge(r))
			}
			problem(w, err)
			return
		}
		// Tool calls such as wait_for_human stream for minutes; the server's
		// whole-request read deadline would otherwise cancel them.
		_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
		profile := r.URL.Query().Get("profile")
		if !validProfile(profile) {
			http.Error(w, "profile must be core, browse or full", http.StatusBadRequest)
			return
		}
		ctx := context.WithValue(r.Context(), projectKey{}, p)
		ctx = context.WithValue(ctx, profileKey{}, profile)
		ctx = context.WithValue(ctx, keyIDKey{}, key)
		// The admin key acting as a project (X-OpenBase-Project) is not
		// handed on: it would let a check act as every project. An assistant's
		// token opens nothing but /mcp, so it is no key either.
		if !assistant && r.Header.Get("X-OpenBase-Project") == "" {
			if raw := api.PresentedKey(r); raw != "" {
				ctx = context.WithValue(ctx, rawKeyKey{}, secret.New(raw))
			}
		}
		var state *store.MCPSession
		switch id := r.Header.Get(sessionHeader); {
		case id != "" && r.Method == http.MethodDelete:
			m, err := s.d.DB.EndMCPSession(ctx, p.ID, id)
			if err != nil {
				sessionProblem(w, err)
				return
			}
			s.forget(id)
			s.endRun(m)
			go s.releaseStarted(context.WithoutCancel(ctx), m)
			w.WriteHeader(http.StatusNoContent)
			return
		case id != "":
			m, err := s.d.DB.TouchMCPSession(ctx, p.ID, id)
			if err != nil {
				sessionProblem(w, err)
				return
			}
			state = &m
		case r.Method == http.MethodPost:
			client, name, init, apps, err := initializing(w, r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
				return
			}
			if init {
				id := uuid.NewString()
				// The owner label, unless the client sends one (ClientHeader)
				// by its first tool call: its name and the MCP session id.
				label := clientLabel(cmp.Or(clientLabel(name), "mcp") + " #" + id[:8])
				m, err := s.d.DB.CreateMCPSession(ctx, store.MCPSession{ID: id, ProjectID: p.ID, Client: client, Key: key, Label: label, Apps: apps})
				if err != nil {
					problem(w, err)
					return
				}
				w.Header().Set(sessionHeader, m.ID)
				state = &m
			}
		}
		r = r.WithContext(context.WithValue(ctx, mcpStateKey{}, state))
		if r.Header.Get("Authorization") == "" {
			r.Header.Set("Authorization", "Bearer x-bb-api-key")
		}
		guarded.ServeHTTP(w, r)
	})
}

// authenticate resolves a request's project and the id its connection is
// known by: the API key's, or the grant's when an assistant signed in.
func (s *Server) authenticate(r *http.Request) (p store.Project, key string, assistant bool, err error) {
	if token := api.PresentedKey(r); s.d.Assistants != nil && strings.HasPrefix(token, auth.OAuthAccessPrefix) {
		p, grant, err := s.d.Assistants.Authenticate(r.Context(), token)
		return p, store.OAuthMCPKey(grant), true, err
	}
	p, err = s.d.API.Authenticate(r)
	return p, api.KeyID(r), false, err
}

// EndConnections ends MCP connections whose rows are already gone (a
// revoked assistant's): their runs and the browsers they started.
func (s *Server) EndConnections(ended []store.MCPSession) {
	for _, m := range ended {
		s.forget(m.ID)
		s.endRun(m)
		go s.releaseStarted(context.Background(), m)
	}
}

// maxBody caps an MCP request body.
const maxBody = 24 << 20

func problem(w http.ResponseWriter, err error) {
	code, msg := api.Problem(err)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"statusCode": code, "error": http.StatusText(code), "message": msg})
}

// sessionProblem answers a request for an MCP session that has ended, expired
// or belongs to another project with 404, as the transport specifies.
func sessionProblem(w http.ResponseWriter, err error) {
	if errors.Is(err, contract.ErrNotFound) {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	problem(w, err)
}

// initializing reads a POST body that carries no session ID and reports
// whether it is an initialize request, with the client's name and version
// and its bare name.
// The body is put back for the SDK.
func initializing(w http.ResponseWriter, r *http.Request) (client, name string, init, apps bool, err error) {
	if r.Body == nil {
		return "", "", false, false, nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	_ = r.Body.Close()
	if err != nil {
		return "", "", false, false, fmt.Errorf("request body exceeds %d bytes", maxBody)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	type message struct {
		Method string `json:"method"`
		Params struct {
			ClientInfo   *sdk.Implementation     `json:"clientInfo"`
			Capabilities *sdk.ClientCapabilities `json:"capabilities"`
		} `json:"params"`
	}
	var msgs []message
	if one := (message{}); json.Unmarshal(body, &one) == nil {
		msgs = []message{one}
	} else {
		_ = json.Unmarshal(body, &msgs) // a 2025-03-26 batch
	}
	for _, m := range msgs {
		if m.Method == "initialize" {
			if ci := m.Params.ClientInfo; ci != nil {
				client, name = strings.TrimSpace(ci.Name+" "+ci.Version), ci.Name
			}
			return client, name, true, appsCaps(m.Params.Capabilities), nil
		}
	}
	return "", "", false, false, nil
}

// errNoSession refuses a tool call made outside an MCP session.
var errNoSession = errors.New("this request has no MCP session: initialize first and send the Mcp-Session-Id the server returned")

// conn returns this replica's copy of the call's MCP connection state,
// refreshed from the state its request loaded.
func (s *Server) conn(ctx context.Context, req *sdk.CallToolRequest) (*conn, error) {
	var p store.Project
	var m *store.MCPSession
	if req.Extra != nil && req.Extra.TokenInfo != nil {
		p, _ = req.Extra.TokenInfo.Extra["project"].(store.Project)
		m, _ = req.Extra.TokenInfo.Extra["mcp"].(*store.MCPSession)
	}
	if p.ID == "" {
		return nil, contract.ErrUnauthorized
	}
	if m == nil || m.ProjectID != p.ID {
		return nil, errNoSession
	}
	if !m.Labelled {
		// The first tool call settles the owner label: the stdio bridge
		// sends ClientHeader once its local client has connected, which
		// can be after it initialized.
		label := ""
		if req.Extra.Header != nil {
			label = clientLabel(req.Extra.Header.Get(ClientHeader))
		}
		lm, err := s.d.DB.LabelMCPSession(ctx, m.ID, label)
		if err != nil {
			return nil, err
		}
		m = &lm
	}
	s.mu.Lock()
	c := s.conns[m.ID]
	if c == nil {
		c = &conn{id: m.ID}
		s.conns[m.ID] = c
	}
	c.seen = time.Now()
	s.mu.Unlock()
	c.mu.Lock()
	c.project = p
	c.load(*m)
	c.mu.Unlock()
	return c, nil
}

// forget drops this replica's copy of an ended MCP connection.
func (s *Server) forget(id string) {
	s.mu.Lock()
	delete(s.conns, id)
	s.mu.Unlock()
}

// endRun ends an ended MCP connection's run.
func (s *Server) endRun(m store.MCPSession) {
	if m.Run == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	status := store.RunCompleted
	if _, err := s.d.DB.UpdateRun(ctx, m.ProjectID, m.Run, store.RunUpdate{Status: &status}); err != nil && !errors.Is(err, store.ErrRunEnded) {
		s.log.Warn("could not end MCP run", "run", m.Run, "error", err.Error())
	}
}

// releaseStarted releases the sessions an ended MCP connection created that
// are still running: the agent that drove them has gone, and they would
// otherwise hold a slot until their idle timeout. Sessions it only chose
// with session_use belong to someone else and keep running.
func (s *Server) releaseStarted(ctx context.Context, m store.MCPSession) {
	for _, id := range m.Started {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		if _, err := s.d.Sessions.Release(ctx, m.ProjectID, id); err != nil && !errors.Is(err, contract.ErrNotFound) {
			s.log.Warn("could not release a session of an ended MCP connection", "session", id, "error", err.Error())
		}
		cancel()
	}
}

// expireConns ends MCP connections idle for mcpIdle, on every replica's
// behalf: each expired row is returned to one replica, which ends its run.
func (s *Server) expireConns(ctx context.Context) {
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ended, err := s.d.DB.ExpireMCPSessions(sctx, time.Now().Add(-mcpIdle))
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("could not expire idle MCP sessions; will retry", "error", err.Error())
		}
		return
	}
	for _, m := range ended {
		s.endRun(m)
		go s.releaseStarted(context.WithoutCancel(ctx), m)
	}
	if len(ended) > 0 {
		s.log.Info("ended idle MCP sessions", "count", len(ended))
	}
	s.mu.Lock()
	for id, c := range s.conns {
		if time.Since(c.seen) > mcpIdle {
			delete(s.conns, id)
		}
	}
	s.mu.Unlock()
}

// scriptURL reports whether a URL would run JavaScript when opened. Browsers
// drop ASCII tabs and newlines anywhere in a URL and trim leading control
// characters and spaces, so those cannot hide the scheme.
func scriptURL(raw string) bool {
	s := strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, raw)
	s = strings.TrimLeftFunc(s, func(r rune) bool { return r <= ' ' })
	return len(s) >= 11 && strings.EqualFold(s[:11], "javascript:")
}

// openable refuses a javascript: URL unless the project enables evaluate:
// opening one runs code in the page, which is what evaluate gates. In local
// mode it refuses local files (localSide.fileRefused); on a server the CDP
// filter does.
func (s *Server) openable(ctx context.Context, k *call, raw string) error {
	if s.local != nil {
		// Local mode has evaluate on: it is the person's own browser.
		return s.local.fileRefused(raw)
	}
	if !scriptURL(raw) {
		return nil
	}
	on, err := s.d.DB.MCPEvaluate(ctx, k.project.ID)
	if err != nil {
		return err
	}
	if !on {
		return errors.New("javascript: URLs run code in the page, which this project allows only with evaluate on")
	}
	return nil
}

// call is one tool invocation.
type call struct {
	s *Server
	c *conn
	// project is the connection's project as the call started. Work the
	// call leaves running (a held action's page load) reads it, never
	// c.project, which the connection's next call rewrites.
	project store.Project
	req     *sdk.CallToolRequest
	tool    string   // the tool's name
	driving bool     // the call drives the browser: refused while a person holds control
	step    string   // the activity stream's id for this call, once it has a session
	verdict judged   // the page load's verdict, when the call loaded a document
	embed   bool     // put a view-scope embed token in the result's _meta
	session string   // OpenBase session the call used, for its step
	shot    []byte   // JPEG to attach to the call's step
	secrets []string // values typed into secret fields, masked in the step
	warn    string   // a line appended to the result, such as a near end
	kept    bool     // the call's session was extended already
	b       *browser.Browser
	page    string    // target of the tab the call acts on (on)
	began   time.Time // when the call had its browser (on)
	notes   []string  // crash notes to put at the top of the response
	// halt stops a driving call, with a *humanInControl cause, when a
	// person takes control while it runs, or a *tabOwned one when its tab is
	// given to someone else.
	halt context.CancelCauseFunc
	// arm starts the call's page deadline (watch) once it has its browser.
	arm func()
	// targets are the elements the call acted on, navved whether it loaded
	// a new document, capturing whether recording for compile is on
	// (capture.go).
	targets   []compile.Target
	navved    bool
	capturing *bool
	// watched is the owned tab a driving call acts on (tabGate).
	watched atomic.Pointer[tabWatch]
	// tabArg: the tool takes a tab argument (tabGate asks for one while
	// tabs are owned).
	tabArg bool
}

// typed notes a value about to be typed into t; when the field takes a
// secret, the value is masked wherever it appears in the call's step.
func (k *call) typed(ctx context.Context, b *browser.Browser, tab string, t browser.Target, value string) {
	if value != "" && b.Secret(ctx, tab, t) {
		k.secrets = append(k.secrets, value)
	}
}

// result is what a tool returns: compact text plus optional images.
type result struct {
	text   string
	images []image
	step   bool // a browser step: screenshot the page afterwards
	// verdict is the page load's verdict, when the call loaded a document.
	// It travels on the result, not on the call, because a held action's
	// run can still be going when the call returns (watchHolds).
	verdict judged
}

type image struct {
	data []byte
	mime string
}

func textf(format string, args ...any) result { return result{text: fmt.Sprintf(format, args...)} }

// toolProps are a tool's documented argument names.
func (s *Server) toolProps(name string) map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.props[name]
}

// recorded marks tools whose calls are not run steps (run bookkeeping).
var unrecorded = map[string]bool{"run_start": true, "run_end": true, "run_info": true}

// add registers a tool whose calls are recorded as run steps.
func add[In any](s *Server, t *sdk.Tool, h func(ctx context.Context, k *call, in In) (result, error)) {
	hint(t)
	schema, err := jsonschema.ForType(reflect.TypeFor[In](), &jsonschema.ForOptions{})
	if err != nil {
		panic(fmt.Sprintf("tool %s: %v", t.Name, err))
	}
	s.mu.Lock()
	if s.props == nil {
		s.props = map[string]map[string]bool{}
	}
	s.props[t.Name] = schemaProps(schema)
	s.mu.Unlock()
	tabArg := hasTabArg(reflect.TypeFor[In]())
	if s.local != nil {
		s.local.define(t, schema, func(ctx context.Context, k *call, raw json.RawMessage) (result, error) {
			var in In
			if len(raw) > 0 && string(raw) != "null" {
				if err := json.Unmarshal(raw, &in); err != nil {
					return result{}, fmt.Errorf("invalid arguments: %w", err)
				}
			}
			k.tabArg = tabArg
			run, done := k.watch(ctx, raw)
			defer done()
			res, err := h(run, k, in)
			k.noteStopped(err)
			return res, k.stuck(run, err)
		})
		return
	}
	sdk.AddTool(s.srv, t, func(ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, any, error) {
		c, err := s.conn(ctx, req)
		if err != nil {
			return nil, nil, err
		}
		c.mu.Lock()
		project := c.project
		c.mu.Unlock()
		k := &call{s: s, c: c, project: project, req: req, tool: t.Name, driving: drives(t.Name, req.Params.Arguments), tabArg: tabArg}
		start := time.Now()
		run := ctx
		if k.driving {
			// A person taking control mid-call stops the call (watchControl).
			var halt context.CancelCauseFunc
			run, halt = context.WithCancelCause(ctx)
			defer halt(nil)
			k.halt = halt
		}
		run, done := k.watch(run, req.Params.Arguments)
		defer done()
		res, err := h(run, k, in)
		var hic *humanInControl
		var owned *tabOwned
		if cause := context.Cause(run); err != nil && errors.As(cause, &hic) {
			err = hic
		} else if err != nil && errors.As(cause, &owned) {
			err = owned
		}
		k.noteStopped(err)
		err = k.stuck(run, err)
		if res.verdict.has {
			k.verdict = res.verdict
		}
		if t.Name != "session_release" && t.Name != "session_extend" {
			k.touch(ctx)
		}
		if err != nil {
			err = s.endedCall(ctx, k, k.lost(ctx, err))
		} else if k.session != "" {
			s.noteURL(k.session)
		}
		if k.b != nil && err == nil {
			k.remember()
		}
		if k.warn != "" && err == nil {
			res.text = strings.TrimSpace(res.text + "\n" + k.warn)
		}
		notes := withHoldNotes(s.holdNotes(ctx, k), strings.Join(k.notes, "\n"))
		if k.session != "" {
			notes = withHoldNotes(k.c.takeNotes(k.session), notes)
			notes = withHoldNotes(s.annotationNote(context.WithoutCancel(ctx), k), notes)
		}
		out := &sdk.CallToolResult{}
		if err != nil {
			out.IsError = true
			out.Content = []sdk.Content{&sdk.TextContent{Text: withHoldNotes(notes, describe(err))}}
			var hic *humanInControl
			var owned *tabOwned
			if errors.As(err, &hic) {
				out.StructuredContent = hic.structured()
			} else if errors.As(err, &owned) {
				out.StructuredContent = owned.structured()
			}
			out.Meta = exitMeta(err)
		} else {
			res.text = withHoldNotes(notes, res.text)
			if res.text != "" {
				out.Content = append(out.Content, &sdk.TextContent{Text: res.text})
			}
			for _, img := range res.images {
				out.Content = append(out.Content, &sdk.ImageContent{Data: img.data, MIMEType: img.mime})
			}
			if len(out.Content) == 0 {
				out.Content = []sdk.Content{&sdk.TextContent{Text: "ok"}}
			}
		}
		s.finished(context.WithoutCancel(ctx), k, req.Params.Arguments, err, start)
		out.Meta = s.meta(context.WithoutCancel(ctx), k)
		if !unrecorded[t.Name] {
			s.record(context.WithoutCancel(ctx), k, t.Name, req.Params.Arguments, res, err, start)
		}
		return out, nil, nil
	})
}

// describe turns an error into an actionable message for the agent. It is
// never empty: an error with no text still says that the call failed.
func describe(err error) string {
	if msg := strings.TrimSpace(describeErr(err)); msg != "" {
		return msg
	}
	return "the call failed without saying why; check the session with session_info and try again"
}

func describeErr(err error) string {
	var ended *endedError
	var start startFailed
	var hung *pageStuck
	switch {
	case errors.As(err, &hung):
		return hung.Error()
	case errors.As(err, &ended):
		return ended.Error()
	case errors.As(err, &start):
		return start.Error()
	case errors.Is(err, contract.ErrNotRunning):
		return "the session is not running (it may have timed out or been released); create a new one with session_create"
	case errors.Is(err, contract.ErrNotFound):
		return "not found: check the id (sessions_list shows this project's sessions)"
	case errors.Is(err, browser.ErrClosed):
		return err.Error() + "; check it with session_info or create a new one with session_create"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out; the page may still be loading, try wait_for or a longer timeoutMs"
	}
	if msg, ok := browser.Plain(err); ok {
		return msg
	}
	if code, msg := api.Problem(err); code != http.StatusServiceUnavailable || msg != "service unavailable" {
		return msg
	}
	return err.Error()
}

// session resolves the session a call acts on: the given id or the
// connection's current one. It must belong to the project and be running.
func (k *call) sessionID(ctx context.Context, id string) (store.Session, error) {
	return k.sessionFor(ctx, id, "session_use", false)
}

// sessionFor is sessionID for a tool that takes force: a session another
// client started is refused, naming its owner, unless force is set or this
// connection has used it before.
func (k *call) sessionFor(ctx context.Context, id, tool string, force bool) (store.Session, error) {
	// A call that needs a page gets one: started when the connection has
	// none, in place of a current one that failed, or in place of the ended
	// or unknown session it names (replace).
	starts := startsSession(k.tool, k.driving)
	named := id != ""
	if named {
		id = k.replacement(id)
	}
	k.c.mu.Lock()
	if id == "" {
		id = k.c.session
	}
	last := k.c.last
	k.c.mu.Unlock()
	if id == "" {
		if last != "" {
			if r, err := k.s.d.DB.Get(ctx, k.project.ID, last); err == nil && r.Status != store.Running {
				k.session = r.ID
				return k.replace(ctx, r, tool, force, starts, false, true)
			}
		}
		if !starts || k.tool != "navigate" {
			return store.Session{}, errors.New(noSession)
		}
		started, err := k.autoStart(ctx, nil, "")
		if err != nil {
			return store.Session{}, err
		}
		return k.sessionFor(ctx, started, tool, force)
	}
	if uuid.Validate(id) != nil {
		// A malformed id is a mistake in the call: report it rather than hide
		// it behind a new session.
		return store.Session{}, fmt.Errorf("%q is not a session id", id)
	}
	r, err := k.s.d.DB.Get(ctx, k.project.ID, id)
	if err != nil {
		if !named || !starts || !errors.Is(err, contract.ErrNotFound) {
			return r, err
		}
		// An id this project has no session for: a page call gets a new
		// session rather than an error the agent cannot act on.
		started, serr := k.autoStart(ctx, nil, fmt.Sprintf("session %q does not exist in this project", id))
		if serr != nil {
			return store.Session{}, serr
		}
		k.replaced(id, started)
		return k.sessionFor(ctx, started, tool, force)
	}
	k.session = r.ID
	k.c.mu.Lock()
	used := k.c.owned[r.ID]
	k.c.mu.Unlock()
	if r.Status != store.Running {
		return k.replace(ctx, r, tool, force, starts, named, used || owns(r, k.c.key, k.c.label))
	}
	if !force && !used && !owns(r, k.c.key, k.c.label) {
		return r, notYours(r, tool)
	}
	k.use(ctx, r.ID)
	if err := k.gate(ctx, r); err != nil {
		return r, err
	}
	k.watchControl(ctx, r.ID)
	return k.keep(ctx, r)
}

// lost explains a browser connection that closed under a call: when the
// session ended with it, why, else the plain error.
func (k *call) lost(ctx context.Context, err error) error {
	if k.session == "" || !errors.Is(err, browser.ErrClosed) {
		return err
	}
	// The sandbox's exit reaches the session row a moment after the
	// connection drops.
	for range 10 {
		r, gerr := k.s.d.DB.Get(ctx, k.project.ID, k.session)
		if gerr != nil {
			return err
		}
		if r.Status != store.Running {
			return k.ended(ctx, r)
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(300 * time.Millisecond):
		}
	}
	return err
}

// remember keeps the URLs of the session's open tabs.
func (k *call) remember() {
	tabs, _ := k.b.Tabs()
	urls := make([]string, 0, len(tabs))
	for _, t := range tabs {
		if t.URL != "" && t.URL != "about:blank" {
			urls = append(urls, t.URL)
		}
	}
	k.c.mu.Lock()
	if k.c.tabs == nil {
		k.c.tabs = map[string][]string{}
	}
	k.c.tabs[k.session] = urls
	k.c.mu.Unlock()
}

// use makes a session current, adds it to the sessions the connection
// owns (both stored for every replica) and links the connection's run to it.
func (k *call) use(ctx context.Context, id string) {
	k.c.mu.Lock()
	if k.c.session != id || !k.c.owned[id] {
		k.c.session = id
		if k.c.owned == nil {
			k.c.owned = map[string]bool{}
		}
		k.c.owned[id] = true
		if err := k.c.saved(k.s.d.DB.SetMCPCurrent(ctx, k.c.id, id)); err != nil {
			k.s.log.Warn("could not store the MCP session's current session", "error", err.Error())
		}
	}
	k.c.last = id
	k.c.mu.Unlock()
	k.session = id
	k.started()
}

// browser returns the session's browser connection; opening is as in
// browserSession.
func (k *call) browser(ctx context.Context, id string, opening ...browser.Opening) (*browser.Browser, error) {
	_, b, _, err := k.browserSession(ctx, id, opening...)
	return b, err
}

// record stores the call as a step of the connection's run, creating the
// run on the first call.
func (s *Server) record(ctx context.Context, k *call, name string, args json.RawMessage, res result, callErr error, start time.Time) {
	run, err := s.ensureRun(ctx, k)
	if err != nil {
		s.log.Warn("could not start MCP run", "error", err.Error())
		return
	}
	st := store.Step{Kind: "tool", Name: name, SessionID: k.session, Input: redact(args, k.secrets), StartedAt: start, DurationMs: time.Since(start).Milliseconds()}
	if callErr != nil {
		st.Error = clip(scrub(describe(callErr), k.secrets), 2000)
	} else {
		out := map[string]any{"text": clip(scrub(res.text, k.secrets), 2000), "images": len(res.images)}
		if c := s.capture(ctx, k, name); c != nil {
			if raw, err := json.Marshal(c); err == nil {
				if hid, ok := hideSecrets(raw, k.secrets); ok {
					out["capture"] = json.RawMessage(hid)
				}
			}
		}
		st.Output, _ = json.Marshal(out)
	}
	shot := k.shot
	k.c.mu.Lock()
	shots := k.c.shots
	k.c.mu.Unlock()
	if shot == nil && res.step && callErr == nil && shots && k.session != "" && !k.strict(ctx) {
		// The step's screenshot is best effort: a browser that needs
		// reconnecting must not hold the call's answer back.
		shotCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		shot = s.stepShot(shotCtx, k)
		cancel()
	}
	if shot != nil {
		if a, err := s.saveArtifact(ctx, k.project.ID, k.session, "screenshot", name+".jpg", "image/jpeg", bytes.NewReader(shot)); err == nil {
			st.ScreenshotID = a.ID
		}
	}
	if _, err := s.d.DB.AddStep(ctx, k.project.ID, run, st); err != nil {
		if errors.Is(err, store.ErrRunEnded) {
			k.c.mu.Lock()
			if k.c.run == run {
				k.c.run, k.c.compile = "", false
				_ = k.c.saved(s.d.DB.ClearMCPRun(ctx, k.c.id, run))
			}
			k.c.mu.Unlock()
			return
		}
		s.log.Warn("could not record MCP step", "run", run, "error", err.Error())
	}
}

// stepShot is the screenshot kept with a step, its form fields painted
// over. Measuring the fields needs the page to answer, which a held page
// load stops until it is decided: in a safe-action session the shot is
// given up as soon as one shows up, and not taken while one is pending.
func (s *Server) stepShot(ctx context.Context, k *call) []byte {
	b, err := s.driver.Get(ctx, k.session)
	if err != nil {
		return nil
	}
	// The call's own tab; while ownership is active, never a tab private to
	// another principal (the active tab is shared and may be one).
	tab := ""
	if k.req != nil {
		tab, _ = k.callTab()
	}
	if owners, err := s.d.DB.TabOwners(ctx, k.session); err != nil {
		return nil
	} else if len(owners) > 0 {
		page, err := b.TargetOf(tab)
		if err != nil {
			return nil
		}
		tabs, _ := b.Tabs()
		if o, _, ok := effectiveOwner(owners, tabs, page); ok && o.Private && (k.c == nil || o.Owner != k.principal()) {
			return nil
		}
		tab = page
	}
	shoot := func(ctx context.Context) ([]byte, error) {
		return b.Screenshot(ctx, tab, browser.ScreenshotOptions{Format: "jpeg", Quality: 45, Mask: true})
	}
	r, err := s.d.DB.Get(ctx, k.project.ID, k.session)
	if err != nil || r.Observe.SafeActions == nil {
		img, _ := shoot(ctx)
		return img
	}
	pending, err := s.d.Sessions.Actions(ctx, r, contract.ActionPending, 0)
	if err != nil || slices.ContainsFunc(pending, blocksPage) {
		return nil
	}
	var img []byte // written by run; read only once run has returned
	_, blocked, err := s.watchHolds(ctx, r, actionIDs(pending), func(ctx context.Context) error {
		var err error
		img, err = shoot(ctx)
		return err
	})
	if blocked || err != nil {
		return nil
	}
	return img
}

func (s *Server) ensureRun(ctx context.Context, k *call) (string, error) {
	k.c.mu.Lock()
	defer k.c.mu.Unlock()
	if k.c.run != "" {
		if k.session != "" {
			s.linkRun(ctx, k.c, k.session)
		}
		return k.c.run, nil
	}
	meta, _ := json.Marshal(map[string]string{"client": k.c.client})
	task := "MCP session"
	if k.c.client != "" {
		task = "MCP session from " + k.c.client
	}
	r, err := s.d.DB.CreateRun(ctx, store.Run{ProjectID: k.project.ID, SessionID: k.session, Source: "mcp", Task: task, Metadata: meta})
	if err != nil {
		return "", err
	}
	// Another replica may have started the connection's run meanwhile; the
	// first one stored wins and this one ends unused.
	m, err := s.d.DB.ClaimMCPRun(ctx, k.c.id, r.ID)
	if err != nil || m.Run != r.ID {
		status := store.RunCompleted
		_, _ = s.d.DB.UpdateRun(ctx, k.project.ID, r.ID, store.RunUpdate{Status: &status})
	}
	if err != nil {
		return "", err
	}
	k.c.version = 0
	k.c.load(m)
	return m.Run, nil
}

// linkRun sets the run's session the first time it uses one. c.mu is held.
func (s *Server) linkRun(ctx context.Context, c *conn, session string) {
	r, err := s.d.DB.Run(ctx, c.project.ID, c.run)
	if err != nil || r.SessionID != "" || r.Status != store.RunRunning {
		return
	}
	_, _ = s.d.DB.UpdateRun(ctx, c.project.ID, c.run, store.RunUpdate{SessionID: &session})
}

var secretKeys = []string{"password", "secret", "token", "contentbase64", "content"}

// typedKeys hold values a tool types into a field or selects; a step keeps
// only their length, whatever the field.
var typedKeys = []string{"value", "text", "values", "params"}

// secretParam matches a URL query parameter that carries a credential:
// signing keys of CDP links, live-view, handoff, artifact and grader
// tokens, OAuth codes and cloud-storage signatures.
var secretParam = regexp.MustCompile(`(?i)([?&;](?:signingkey|live|token|access_token|refresh_token|id_token|code|signature|sig|api_?key|key|x-amz-[a-z-]+|x-goog-[a-z-]+)=)[^&#\s"'<>]+`)

// fieldValue matches the value of a form field in page text: a value="..."
// attribute, or the quoted value that ends a snapshot line, after an
// element's ref ([ref=e12]: "..." in the tree, = "..." in the compact form,
// where a <select>'s line goes on with " options: A | B").
var fieldValue = regexp.MustCompile(`(?m)(\bvalue=)("(?:[^"\\\n]|\\.)*"|'[^'\n]*')|(\[ref=[^\]\s]+\]: )("(?:[^"\\\n]|\\.)*")[ \t]*$|(^[ \t]*\[[^\]\s]+\] [^\n]*? = )("(?:[^"\\\n]|\\.)*")([ \t]*$| options: )`)

// changedField matches an element of the change report after an action
// whose value changed: `~ textbox "Name" [ref=e5]: "new" (was "old")`, or
// `(was "old")` alone for a field that was emptied. The parentheses list the
// old name, state and value in that order, so the old value is the last
// quoted text there.
var changedField = regexp.MustCompile(`(?m)^([ \t]*~ ([a-z]+)\b[^\n]*?\[ref=[^\]\s]+\])(?:: ("(?:[^"\\\n]|\\.)*"))? \(was ((?:[^"\n]|"(?:[^"\\\n]|\\.)*")*)\)[ \t]*$`)

// newText matches the page text a change report shows after an action
// (`+ text "3 results for lamp"`, `text gone: "Loading"`). Pages repeat what
// was typed there, in a field that does not say so.
var newText = regexp.MustCompile(`(?m)^([ \t]*\+ text |text gone: )("(?:[^"\\\n]|\\.)*")[ \t]*$`)

// treeField matches a form field with a value in the tree view
// (`- textbox "Name" [ref=e3]: "Ada"`), and treeText a text line; Chromium
// shows a field's value again as the field's child text.
var (
	treeField = regexp.MustCompile(`^([ \t]*)- [^\n]*\[ref=[^\]\s]+\]: "(?:[^"\\\n]|\\.)*"[ \t]*$`)
	treeText  = regexp.MustCompile(`^([ \t]*)- text: ("(?:[^"\\\n]|\\.)*")[ \t]*$`)
	// treeChosen matches the option a <select> has chosen, which is its value.
	treeChosen = regexp.MustCompile(`^([ \t]*- option )("(?:[^"\\\n]|\\.)*")([^\n]*\[selected\][^\n]*)$`)
)

// fieldChildText masks the text lines nested under a form field that has a
// value in the tree view, which repeat the value, and the name of a
// <select>'s chosen option.
func fieldChildText(s string) string {
	if !strings.Contains(s, "]: \"") {
		return s
	}
	lines := strings.Split(s, "\n")
	field := -1 // the indent of the field whose children these lines are
	for i, l := range lines {
		indent := len(l) - len(strings.TrimLeft(l, " \t"))
		if field >= 0 && indent > field {
			if m := treeText.FindStringSubmatch(l); m != nil {
				lines[i] = m[1] + "- text: " + charsOf(m[2])
			} else if m := treeChosen.FindStringSubmatch(l); m != nil {
				lines[i] = m[1] + charsOf(m[2]) + m[3]
			}
			continue
		}
		field = -1
		if m := treeField.FindStringSubmatch(l); m != nil {
			field = len(m[1])
		}
	}
	return strings.Join(lines, "\n")
}

// selectedOptions matches the first line of select_option's result, which
// names the options it picked: `selected ["Large"]`.
var selectedOptions = regexp.MustCompile(`(?m)^(selected )(\[[^\n]*\])[ \t]*$`)

var quotedText = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"`)

// valueRoles are the roles whose old value a change report lists even when
// the field is empty now.
var valueRoles = map[string]bool{"textbox": true, "searchbox": true, "combobox": true, "spinbutton": true, "slider": true, "listbox": true}

// charsOf is a quoted value as its length.
func charsOf(q string) string {
	v, err := strconv.Unquote(q)
	if err != nil {
		v = q[1 : len(q)-1]
	}
	return fmt.Sprintf("[%d chars]", utf8.RuneCountInString(v))
}

// scrub removes from text kept in a step what a page's fields hold and
// credentials: field values and a change report's new text (kept as their
// length), secret query values in links, and the given typed secrets.
func scrub(s string, secrets []string) string {
	s = fieldChildText(s)
	s = changedField.ReplaceAllStringFunc(s, func(m string) string {
		g := changedField.FindStringSubmatch(m)
		line, now, was := g[1], g[3], g[4]
		if now != "" {
			line += ": " + charsOf(now)
		}
		if q := quotedText.FindAllStringIndex(was, -1); len(q) > 0 && (now != "" || valueRoles[g[2]]) {
			last := q[len(q)-1]
			was = was[:last[0]] + charsOf(was[last[0]:last[1]]) + was[last[1]:]
		}
		return line + " (was " + was + ")"
	})
	s = fieldValue.ReplaceAllStringFunc(s, func(m string) string {
		g := fieldValue.FindStringSubmatch(m)
		for i := 1; i+1 < len(g); i += 2 {
			if g[i] != "" {
				// The compact form's last group is what follows its value:
				// the line's end, or a <select>'s options.
				tail := ""
				if i == 5 {
					tail = g[7]
				}
				return g[i] + charsOf(g[i+1]) + tail
			}
		}
		return m
	})
	s = newText.ReplaceAllStringFunc(s, func(m string) string {
		g := newText.FindStringSubmatch(m)
		return g[1] + charsOf(g[2])
	})
	s = selectedOptions.ReplaceAllStringFunc(s, func(m string) string {
		g := selectedOptions.FindStringSubmatch(m)
		return g[1] + charsOf(g[2])
	})
	s = secretParam.ReplaceAllString(s, "${1}[redacted]")
	for _, v := range secrets {
		if v != "" {
			s = strings.ReplaceAll(s, v, fmt.Sprintf("[%d chars]", utf8.RuneCountInString(v)))
		}
	}
	return s
}

// mask hides a string's content but keeps its length.
func mask(v any) any {
	switch x := v.(type) {
	case string:
		return fmt.Sprintf("[%d chars]", utf8.RuneCountInString(x))
	case []any:
		for i := range x {
			x[i] = mask(x[i])
		}
	case map[string]any:
		// A compiled function's params: every value, at any depth.
		for k, val := range x {
			x[k] = mask(val)
		}
	case float64, bool:
		return fmt.Sprintf("[%d chars]", len(fmt.Sprint(x)))
	}
	return v
}

// redact keeps a step's input small and drops what a page was given or
// what looks secret: typed and selected values (kept as their length), keys
// named like secrets, the typed secrets the browser flagged, and credentials
// in links.
func redact(args json.RawMessage, secrets []string) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(args, &m) != nil {
		return nil
	}
	var walk func(v any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			for _, key := range typedKeys {
				if val, ok := x[key]; ok {
					x[key] = mask(val)
				}
			}
			for key, val := range x {
				if slices.Contains(typedKeys, key) {
					continue
				}
				lk := strings.ToLower(key)
				hidden := false
				for _, s := range secretKeys {
					if strings.Contains(lk, s) {
						hidden = true
					}
				}
				if hidden {
					if str, ok := val.(string); ok {
						x[key] = fmt.Sprintf("[%d chars]", utf8.RuneCountInString(str))
						continue
					}
				}
				x[key] = walk(val)
			}
		case []any:
			for i := range x {
				x[i] = walk(x[i])
			}
		case string:
			return clip(scrub(x, secrets), 500)
		}
		return v
	}
	out, _ := json.Marshal(walk(m))
	if len(out) > 8<<10 {
		out, _ = json.Marshal(map[string]string{"truncated": clip(string(out), 4000)})
	}
	return out
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// saveArtifact stores bytes as a project artifact.
func (s *Server) saveArtifact(ctx context.Context, project, sessionID, kind, name, contentType string, r io.Reader) (store.Artifact, error) {
	id := uuid.NewString()
	counter := &countingReader{r: r}
	if err := s.d.Blobs.Put(keys.ForProject(ctx, project), id, counter); err != nil {
		_ = s.d.Blobs.Remove(context.WithoutCancel(ctx), id)
		return store.Artifact{}, err
	}
	a, err := s.d.DB.CreateArtifact(ctx, store.Artifact{ID: id, ProjectID: project, SessionID: sessionID, Kind: kind, Name: name, ContentType: contentType, Size: counter.n})
	if err != nil {
		_ = s.d.Blobs.Remove(context.WithoutCancel(ctx), id)
	}
	return a, err
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// readArtifact loads a stored artifact's bytes.
func (s *Server) readArtifact(ctx context.Context, id string) ([]byte, error) {
	f, err := s.d.Blobs.Open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, 64<<20))
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
