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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/api"
	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/browser"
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
	Logger   *slog.Logger
}

// Server is the OpenBase MCP server.
type Server struct {
	d      Deps
	log    *slog.Logger
	driver *browser.Driver
	srv    *sdk.Server

	mu    sync.Mutex
	conns map[*sdk.ServerSession]*conn
	urls  map[string]string // session id: the page it was last on

	stop context.CancelFunc
	done chan struct{}

	// evaluateOn reads whether a project has evaluate on; tests replace it.
	evaluateOn func(ctx context.Context, project string) (bool, error)
}

// conn is the state of one MCP connection: its current browser session and
// the eval run its tool calls are recorded into.
type conn struct {
	mu      sync.Mutex
	project store.Project
	client  string          // MCP client name and version
	key     string          // API key id
	label   string          // owner label: client name and process or connection id
	session string          // current OpenBase session
	last    string          // the session used most recently, kept after it ends
	owned   map[string]bool // sessions this connection created or chose to use, all in the project
	run     string          // active run, created on the first recorded call
	shots   bool            // screenshot the page after each browser step
	// tabs are the URLs each session had open after its last browser call,
	// to name them when the session dies.
	tabs map[string][]string
	// held lists, per session, the requests this connection was told are
	// held for a decision, until it reports their outcome (holds.go).
	held map[string][]contract.Action
}

// protocolVersions are the MCP versions served. 2026-07-28 drops sessions,
// and the tools keep per-connection state (the current browser session and
// the eval run), so clients negotiate one of these.
var protocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

const instructions = `OpenBase runs real Chromium sessions for you to see, test and prove web UIs.
Start with session_create (it becomes the current session; tools also take sessionId). Read pages with snapshot: it lists elements with refs like [ref=e42] that click, type, fill, select_option, hover, drag, press, scroll and screenshot accept. To reach a dev server on your machine, run "openbase tunnel <port>" there, then tunnel_attach, then open http://localhost:<port>.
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
	s := &Server{d: d, log: d.Logger, conns: map[*sdk.ServerSession]*conn{}}
	s.evaluateOn = d.DB.MCPEvaluate
	s.driver = browser.NewDriver(d.Sessions.BrowserEndpoint, d.Logger)
	if d.API != nil {
		s.driver.OnActivity(func(id string, a browser.Activity) { d.API.Publish(id, a.Type, a.Data) })
		// An open activity stream keeps the session's browser watched, so
		// navigations, tabs and dialogs the person causes are reported too.
		d.API.SetWatcher(func(ctx context.Context, id string) {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			_, _ = s.driver.Get(ctx, id)
		})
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
	s.srv.AddReceivingMiddleware(s.listTools)
	s.sessionTools()
	s.lifetimeTools()
	s.actionTools()
	s.challengeTools()
	s.pageTools()
	s.devTools()
	s.runTools()
	s.observeTools()
	s.verifyTools()
	s.embedTools()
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

// listTools answers tools/list with the tools the caller's project can use.
func (s *Server) listTools(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		res, err := next(ctx, method, req)
		list, ok := res.(*sdk.ListToolsResult)
		if err != nil || !ok || list == nil {
			return res, err
		}
		var project string
		if x := req.GetExtra(); x != nil && x.TokenInfo != nil {
			p, _ := x.TokenInfo.Extra["project"].(store.Project)
			project = p.ID
		}
		hidden := s.hiddenTools(ctx, project)
		if len(hidden) == 0 {
			return res, nil
		}
		out := *list
		out.Tools = make([]*sdk.Tool, 0, len(list.Tools))
		for _, t := range list.Tools {
			if !hidden[t.Name] {
				out.Tools = append(out.Tools, t)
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

// sweepRuns ends abandoned runs at startup and then periodically.
func (s *Server) sweepRuns(ctx context.Context) {
	defer close(s.done)
	t := time.NewTicker(runSweepTick)
	defer t.Stop()
	for {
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
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type projectKey struct{}

type keyIDKey struct{}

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

// Handler serves MCP over Streamable HTTP. Requests authenticate with a
// project API key exactly as the REST API does.
func (s *Server) Handler() http.Handler {
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s.srv }, &sdk.StreamableHTTPOptions{
		Logger:         s.log,
		SessionTimeout: time.Hour,
		// Every request needs a project API key, which a DNS-rebinding page
		// cannot send, and deployments behind a local reverse proxy see
		// public Host headers on loopback connections.
		DisableLocalhostProtection: true,
		MaxRequestBodyBytes:        24 << 20,
	})
	verify := func(_ context.Context, _ string, r *http.Request) (*sdkauth.TokenInfo, error) {
		p, ok := r.Context().Value(projectKey{}).(store.Project)
		if !ok {
			return nil, sdkauth.ErrInvalidToken
		}
		// UserID binds each MCP session to its project.
		key, _ := r.Context().Value(keyIDKey{}).(string)
		extra := map[string]any{"project": p, "key": key}
		if raw, ok := r.Context().Value(rawKeyKey{}).(secret.Secret); ok {
			extra["rawKey"] = raw
		}
		return &sdkauth.TokenInfo{UserID: p.ID, Expiration: time.Now().Add(time.Hour), Extra: extra}, nil
	}
	guarded := sdkauth.RequireBearerToken(verify, nil)(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := s.d.API.Authenticate(r)
		if err != nil {
			code, msg := api.Problem(err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]any{"statusCode": code, "error": http.StatusText(code), "message": msg})
			return
		}
		// Tool calls such as wait_for_human stream for minutes; the server's
		// whole-request read deadline would otherwise cancel them.
		_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
		ctx := context.WithValue(r.Context(), projectKey{}, p)
		ctx = context.WithValue(ctx, keyIDKey{}, api.KeyID(r))
		// The admin key acting as a project (X-OpenBase-Project) is not
		// handed on: it would let a check act as every project.
		if r.Header.Get("X-OpenBase-Project") == "" {
			if raw := api.PresentedKey(r); raw != "" {
				ctx = context.WithValue(ctx, rawKeyKey{}, secret.New(raw))
			}
		}
		r = r.WithContext(ctx)
		if r.Header.Get("Authorization") == "" {
			r.Header.Set("Authorization", "Bearer x-bb-api-key")
		}
		guarded.ServeHTTP(w, r)
	})
}

func (s *Server) conn(req *sdk.CallToolRequest) (*conn, error) {
	var p store.Project
	if req.Extra != nil && req.Extra.TokenInfo != nil {
		p, _ = req.Extra.TokenInfo.Extra["project"].(store.Project)
	}
	if p.ID == "" || req.Session == nil {
		return nil, contract.ErrUnauthorized
	}
	ss := req.Session
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.conns[ss]
	if c == nil {
		key, _ := req.Extra.TokenInfo.Extra["key"].(string)
		c = &conn{project: p, key: key, owned: map[string]bool{}, shots: true}
		name := ""
		if ip := ss.InitializeParams(); ip != nil && ip.ClientInfo != nil {
			c.client = strings.TrimSpace(ip.ClientInfo.Name + " " + ip.ClientInfo.Version)
			name = ip.ClientInfo.Name
		}
		if req.Extra.Header != nil {
			c.label = clientLabel(req.Extra.Header.Get(ClientHeader))
		}
		if c.label == "" {
			id := ss.ID()
			if len(id) > 8 {
				id = id[:8]
			}
			c.label = clientLabel(cmp.Or(clientLabel(name), "mcp") + " #" + id)
		}
		s.conns[ss] = c
		go func() {
			_ = ss.Wait()
			s.closeConn(ss)
		}()
	}
	return c, nil
}

// closeConn ends the connection's run when the client goes away.
func (s *Server) closeConn(ss *sdk.ServerSession) {
	s.mu.Lock()
	c := s.conns[ss]
	delete(s.conns, ss)
	s.mu.Unlock()
	if c == nil {
		return
	}
	c.mu.Lock()
	run := c.run
	c.mu.Unlock()
	if run != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		status := store.RunCompleted
		if _, err := s.d.DB.UpdateRun(ctx, c.project.ID, run, store.RunUpdate{Status: &status}); err != nil && !errors.Is(err, store.ErrRunEnded) {
			s.log.Warn("could not end MCP run", "run", run, "error", err.Error())
		}
	}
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
// opening one runs code in the page, which is what evaluate gates.
func (s *Server) openable(ctx context.Context, k *call, raw string) error {
	if !scriptURL(raw) {
		return nil
	}
	on, err := s.d.DB.MCPEvaluate(ctx, k.c.project.ID)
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
	s       *Server
	c       *conn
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
	notes   []string // crash notes to put at the top of the response
	// halt stops a driving call, with a *humanInControl cause, when a
	// person takes control while it runs.
	halt context.CancelCauseFunc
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

// recorded marks tools whose calls are not run steps (run bookkeeping).
var unrecorded = map[string]bool{"run_start": true, "run_end": true, "run_info": true}

// add registers a tool whose calls are recorded as run steps.
func add[In any](s *Server, t *sdk.Tool, h func(ctx context.Context, k *call, in In) (result, error)) {
	hint(t)
	sdk.AddTool(s.srv, t, func(ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, any, error) {
		c, err := s.conn(req)
		if err != nil {
			return nil, nil, err
		}
		k := &call{s: s, c: c, req: req, tool: t.Name, driving: drives(t.Name, req.Params.Arguments)}
		start := time.Now()
		run := ctx
		if k.driving {
			// A person taking control mid-call stops the call (watchControl).
			var halt context.CancelCauseFunc
			run, halt = context.WithCancelCause(ctx)
			defer halt(nil)
			k.halt = halt
		}
		res, err := h(run, k, in)
		var hic *humanInControl
		if cause := context.Cause(run); err != nil && errors.As(cause, &hic) {
			err = hic
		}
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
		out := &sdk.CallToolResult{}
		if err != nil {
			out.IsError = true
			out.Content = []sdk.Content{&sdk.TextContent{Text: withHoldNotes(notes, describe(err))}}
			var hic *humanInControl
			if errors.As(err, &hic) {
				out.StructuredContent = hic.structured()
			}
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

// describe turns an error into an actionable message for the agent.
func describe(err error) string {
	var ended *endedError
	var start startFailed
	switch {
	case errors.As(err, &ended):
		return ended.msg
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
	k.c.mu.Lock()
	if id == "" {
		id = k.c.session
	}
	k.c.mu.Unlock()
	if id == "" {
		k.c.mu.Lock()
		last := k.c.last
		k.c.mu.Unlock()
		if last != "" {
			if r, err := k.s.d.DB.Get(ctx, k.c.project.ID, last); err == nil && r.Status != store.Running {
				k.session = r.ID
				return r, k.ended(ctx, r)
			}
		}
		return store.Session{}, errors.New("no current session: call session_create first, or pass sessionId")
	}
	if uuid.Validate(id) != nil {
		return store.Session{}, fmt.Errorf("%q is not a session id", id)
	}
	r, err := k.s.d.DB.Get(ctx, k.c.project.ID, id)
	if err != nil {
		return r, err
	}
	k.session = r.ID
	if r.Status != store.Running {
		return r, k.ended(ctx, r)
	}
	k.c.mu.Lock()
	used := k.c.owned[r.ID]
	k.c.mu.Unlock()
	if !force && !used && !owns(r, k.c.key, k.c.label) {
		return r, notYours(r, tool)
	}
	k.use(r.ID)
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
		r, gerr := k.s.d.DB.Get(ctx, k.c.project.ID, k.session)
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

// use makes a session current and links the connection's run to it.
func (k *call) use(id string) {
	k.c.mu.Lock()
	k.c.session, k.c.owned[id] = id, true
	k.c.last = id
	k.c.mu.Unlock()
	k.session = id
	k.started()
}

// browser returns the session's browser connection.
func (k *call) browser(ctx context.Context, id string) (*browser.Browser, error) {
	_, b, _, err := k.browserSession(ctx, id)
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
		st.Output, _ = json.Marshal(map[string]any{"text": clip(scrub(res.text, k.secrets), 2000), "images": len(res.images)})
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
		if a, err := s.saveArtifact(ctx, k.c.project.ID, k.session, "screenshot", name+".jpg", "image/jpeg", bytes.NewReader(shot)); err == nil {
			st.ScreenshotID = a.ID
		}
	}
	if _, err := s.d.DB.AddStep(ctx, k.c.project.ID, run, st); err != nil {
		if errors.Is(err, store.ErrRunEnded) {
			k.c.mu.Lock()
			if k.c.run == run {
				k.c.run = ""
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
	shoot := func(ctx context.Context) ([]byte, error) {
		return b.Screenshot(ctx, "", browser.ScreenshotOptions{Format: "jpeg", Quality: 45, Mask: true})
	}
	r, err := s.d.DB.Get(ctx, k.c.project.ID, k.session)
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
	r, err := s.d.DB.CreateRun(ctx, store.Run{ProjectID: k.c.project.ID, SessionID: k.session, Source: "mcp", Task: task, Metadata: meta})
	if err != nil {
		return "", err
	}
	k.c.run = r.ID
	return r.ID, nil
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
var typedKeys = []string{"value", "text", "values"}

// secretParam matches a URL query parameter that carries a credential:
// signing keys of CDP links, live-view, handoff, artifact and grader
// tokens, OAuth codes and cloud-storage signatures.
var secretParam = regexp.MustCompile(`(?i)([?&;](?:signingkey|live|token|access_token|refresh_token|id_token|code|signature|sig|api_?key|key|x-amz-[a-z-]+|x-goog-[a-z-]+)=)[^&#\s"'<>]+`)

// fieldValue matches the value of a form field in page text: a value="..."
// attribute, or the quoted value that ends a snapshot line, after an
// element's ref ([ref=e12]: "..." in the tree, = "..." in the compact form).
var fieldValue = regexp.MustCompile(`(?m)(\bvalue=)("(?:[^"\\\n]|\\.)*"|'[^'\n]*')|(\[ref=[^\]\s]+\]: )("(?:[^"\\\n]|\\.)*")[ \t]*$|(^[ \t]*\[[^\]\s]+\] [^\n]*? = )("(?:[^"\\\n]|\\.)*")[ \t]*$`)

// scrub removes from text kept in a step what a page's fields hold and
// credentials: field values (kept as their length), secret query values in
// links, and the given typed secrets.
func scrub(s string, secrets []string) string {
	s = fieldValue.ReplaceAllStringFunc(s, func(m string) string {
		g := fieldValue.FindStringSubmatch(m)
		for i := 1; i+1 < len(g); i += 2 {
			if g[i] != "" {
				v := g[i+1]
				if u, err := strconv.Unquote(v); err == nil {
					v = u
				} else {
					v = v[1 : len(v)-1]
				}
				return g[i] + fmt.Sprintf("[%d chars]", utf8.RuneCountInString(v))
			}
		}
		return m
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
