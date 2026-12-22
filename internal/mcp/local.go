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
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/browser"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/logins"
	"github.com/afterfault/openbase/internal/navpolicy"
	"github.com/afterfault/openbase/internal/onscreen"
	"github.com/afterfault/openbase/internal/safefile"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/version"
)

// Modes of openbase mcp (OPENBASE_MODE).
const (
	ModeAuto   = "auto"
	ModeLocal  = "local"
	ModeRemote = "remote"
)

// Modes are the accepted OPENBASE_MODE values.
var Modes = []string{ModeAuto, ModeLocal, ModeRemote}

// ModeInput is what the mode choice reads.
type ModeInput struct {
	Setting string // OPENBASE_MODE: auto (or ""), local or remote
	GOOS    string
	// Desktop reports a desktop session (Windows and macOS always; Linux
	// with DISPLAY or WAYLAND_DISPLAY).
	Desktop bool
	// RemoteURL is the configured server, "" when none is configured (no
	// API key here and none saved by openbase up).
	RemoteURL string
	// BrowserErr is why no local browser was found, nil when one was.
	BrowserErr error
	// Answers reports whether a server answers at a URL; called only for
	// a loopback URL on a machine with no desktop session.
	Answers func(rawURL string) bool
}

// ChooseMode decides where openbase mcp drives a browser. A developer
// machine uses its own browser; the server is used when asked
// (OPENBASE_MODE=remote), on a server (a Linux machine with no desktop where
// the configured OpenBase server answers on loopback: OpenBase runs right
// there), or when this machine has no browser to run. It returns local or
// remote, and why, for openbase_status.
func ChooseMode(in ModeInput) (mode, why string) {
	switch in.Setting {
	case ModeRemote:
		return ModeRemote, "OPENBASE_MODE=remote"
	case ModeLocal:
		return ModeLocal, "OPENBASE_MODE=local"
	}
	if in.RemoteURL == "" {
		return ModeLocal, "auto: this machine's browser (no OpenBase server is configured)"
	}
	if !in.Desktop && in.GOOS == "linux" && loopbackURL(in.RemoteURL) && in.Answers != nil && in.Answers(in.RemoteURL) {
		return ModeRemote, "auto: this machine is an OpenBase server (" + in.RemoteURL + " answers on loopback and there is no desktop session)"
	}
	if in.BrowserErr != nil {
		return ModeRemote, "auto: no browser on this machine (" + in.BrowserErr.Error() + "), so the OpenBase server at " + in.RemoteURL
	}
	return ModeLocal, "auto: this machine's browser; the OpenBase server at " + in.RemoteURL + " serves server-only tools and session_create where:\"remote\" (OPENBASE_MODE=remote uses it for everything)"
}

// loopbackURL reports a URL whose host is this machine.
func loopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := u.Hostname()
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// localTools run through the server's own handlers on the local browser:
// same names, arguments and results.
var localTools = map[string]bool{
	"navigate": true, "snapshot": true, "click": true, "drag": true, "hover": true, "type": true, "fill": true,
	"select_option": true, "press": true, "scroll": true, "screenshot": true, "extract": true, "query": true,
	"evaluate": true, "tabs": true, "wait_for": true, "handle_dialog": true, "console_logs": true, "network_requests": true,
	"permissions_grant": true, "check_page": true,
	// Safe-action holds: the local browser daemon holds the requests
	// (internal/localsafe), and the person decides with openbase b too.
	"list_pending_actions": true, "approve_action": true, "reject_action": true, "decide_action": true,
	"site_tools": true, "site_tool_call": true,
}

// localOwn are session tools with a local meaning of their own.
// handoff opens the page in a window on this machine's screen.
// live_view serves a watch-only view on this machine's loopback address.
// wait_for_human, control_state and annotations serve the in-conversation
// view of MCP Apps clients, where a person takes control and points at
// elements.
var localOwn = map[string]bool{"session_create": true, "session_release": true, "session_info": true, "sessions_list": true, "handoff": true, "live_view": true,
	"wait_for_human": true, "control_state": true, "annotations": true}

// RemoteOnly are the server-mode tools local mode cannot serve, each with
// what it needs the server for. With a server configured they are listed
// and forwarded to it; without one a call by name gets this reason and how
// to get the tool.
var RemoteOnly = map[string]string{
	"session_use":          "local mode has one browser session per connection",
	"site_atlas":           "the site atlas is kept per project by the server",
	"compile_run":          "compiling reads the run's recorded steps, which the server stores",
	"run_function":         "compiled functions run in server sessions",
	"repair_step":          "answers a compiled-function run on the server",
	"session_extend":       "local sessions have no idle timeout to extend",
	"recording":            "session recordings are made and stored by the server",
	"audio_record":         "session audio (the virtual speaker and microphone) runs in the server's session sandbox",
	"audio_play":           "session audio (the virtual speaker and microphone) runs in the server's session sandbox",
	"camera_set":           "the session camera runs in the server's session sandbox",
	"record_flow":          "MP4 and GIF recordings are encoded and stored by the server",
	"verify_run":           "proof bundles (video, HAR, trace, digests) are recorded and stored by the server",
	"visual_baseline_save": "visual baselines are stored by the server",
	"visual_compare":       "visual baselines are stored by the server",
	"upload_file":          "files are copied into the session's sandbox by the server",
	"downloads":            "downloads are collected from the session's sandbox and stored by the server",
	"run_start":            "eval runs and their steps are stored by the server",
	"run_end":              "eval runs and their steps are stored by the server",
	"run_info":             "eval runs and their steps are stored by the server",
	"contexts_create":      "named contexts (saved cookies and storage) are kept by the server",
	"contexts_list":        "named contexts (saved cookies and storage) are kept by the server",
	"account_connect":      "connected accounts are saved logins kept by the server",
	"account_wait":         "connected accounts are saved logins kept by the server",
	"account_delete":       "connected accounts are saved logins kept by the server",
	"accounts_list":        "connected accounts are saved logins kept by the server",
	"list_challenges":      "bot challenges are tracked by the server's sandbox",
	"explain_slow":         "timing records are kept by the server",
	"perf_trace":           "traces are stored as server artifacts",
	"crash_reports":        "crash reports are collected from server sandboxes",
	"inbox_create":         "test mailboxes are served by the server",
	"inbox_messages":       "test mailboxes are served by the server",
	"tunnels_list":         "tunnels bring a port to a cloud browser; the local browser reaches localhost directly",
	"tunnel_attach":        "tunnels bring a port to a cloud browser; the local browser reaches localhost directly",
}

// localSessionID names the one session of a local connection.
const localSessionID = "local"

// LocalOptions configure Local.
type LocalOptions struct {
	// Mode is how local mode was chosen (local or auto) and Why the
	// reason, both for openbase_status.
	Mode string
	Why  string
	// Profile is the local browser profile (default "default"); Headed
	// shows the browser window, and Offscreen keeps a headed browser's
	// windows off the screen.
	Profile   string
	Headed    bool
	Offscreen bool
	// Login is the saved login (OPENBASE_LOCAL_LOGIN) each session of the
	// connection starts from and writes back to; "" starts sessions empty.
	Login string
	// Files lets the tools open local files (OPENBASE_LOCAL_FILES).
	Files bool
	// Dir is local mode's state directory (default local.Dir()).
	Dir string
	// ToolProfile is the tool profile: core, browse or full ("" is full).
	ToolProfile string
	// Remote is the OpenBase server for server-only tools and
	// session_create where:"remote"; nil when none is configured or the
	// mode is local.
	Remote *BridgeOptions
	Local  sdk.Transport // default stdio
	Logger *slog.Logger
	// Spawn starts the local browser daemon (default: this executable).
	Spawn func(dir string) error
}

const localInstructions = `OpenBase drives a real Chrome on this machine for you (local mode): it reaches localhost and this machine's network directly. Page tools open the browser when first used. snapshot reads a page: it lists elements with refs like [e42] that click, type, fill, select_option and press accept. ` + savingCalls + ` session_release ends the browser. The first result says which mode serves the tools (again after a switch, and on errors).`

// localSide is openbase mcp serving the page tools on this machine's
// browser, with a server, when configured, for the rest.
type localSide struct {
	o      LocalOptions
	s      *Server
	srv    *sdk.Server
	tools  map[string]*localTool
	order  []string
	listed map[string]bool
	conn   *conn
	remote *bridge // nil without a server

	// opening lets one call at a time open the browser (browser); startErr
	// is why the last try failed, at startErrAt.
	opening    chan struct{}
	startErr   error
	startErrAt time.Time

	mu     sync.Mutex
	client *local.Client
	b      *browser.Browser
	lease  local.Reply
	found  local.Found
	// onRemote is set after session_create where:"remote": the page tools
	// go to the server's session until session_release.
	onRemote bool
	// stamped is set once a local result has said the mode in its text:
	// later results carry it only in _meta, unless they are errors or the
	// mode changed since (onRemote cleared it).
	stamped bool
	// safe is the session's safe-action settings as session_create
	// asked (nil: none); hold is the daemon's hold of the session's
	// browser context, "" before the browser starts; eff the settings in
	// force there (the person's policy made stricter by safe; nil: nothing
	// is held), and safeNotes what of safe was not applied.
	safe      *contract.SafeActions
	hold      string
	eff       *contract.SafeActions
	safeNotes []string
	// login is the saved login of the session ("" none): the one
	// session_create named, else LocalOptions.Login; sync keeps the browser
	// context in step with it while the context runs.
	login string
	sync  *logins.Sync
	// live is the connection's live view, nil until live_view starts it.
	live *localLive
	// ctl is who holds the browser: the agent, or a person who took
	// control in the in-conversation view; ctlChanged is closed and
	// replaced when it changes.
	ctl        store.Control
	ctlChanged chan struct{}
	// anns are what people pointed at in the view, oldest first, with
	// their crop screenshots; annSeq numbers them.
	anns   []store.Annotation
	crops  map[int64][]byte
	annSeq int64
	// steps are the agent's latest page calls, for the view.
	steps []liveStep
	// grant is this connection's view grant (apps.go granting);
	// remoteGrant the server's, for steering calls relayed to it.
	grant, remoteGrant string
}

type localTool struct {
	t   *sdk.Tool
	run func(ctx context.Context, k *call, raw json.RawMessage) (result, error)
}

// define records a tool the server registers (add), to serve or forward.
func (l *localSide) define(t *sdk.Tool, schema *jsonschema.Schema, run func(ctx context.Context, k *call, raw json.RawMessage) (result, error)) {
	tt := *t
	tt.InputSchema = schema
	if _, ok := l.tools[t.Name]; !ok {
		l.order = append(l.order, t.Name)
	}
	l.tools[t.Name] = &localTool{t: &tt, run: run}
}

// newLocal builds the local server and its tools.
func newLocal(o LocalOptions) (*localSide, error) {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Profile == "" {
		o.Profile = local.DefaultProfile
	}
	if err := local.ValidProfile(o.Profile); err != nil {
		return nil, fmt.Errorf("OPENBASE_LOCAL_PROFILE: %w", err)
	}
	if o.Dir == "" {
		d, err := local.Dir()
		if err != nil {
			return nil, err
		}
		o.Dir = d
	}
	if o.Mode == "" {
		o.Mode = ModeLocal
	}
	if o.Login != "" {
		if err := logins.Valid(o.Login); err != nil {
			return nil, fmt.Errorf("OPENBASE_LOCAL_LOGIN: %w", err)
		}
	}
	l := &localSide{o: o, opening: make(chan struct{}, 1), tools: map[string]*localTool{}, listed: map[string]bool{}, conn: &conn{}, login: o.Login,
		ctl: store.Control{Holder: store.HolderAgent}, ctlChanged: make(chan struct{}), grant: rand.Text()}
	l.s = &Server{d: Deps{Logger: o.Logger}, log: o.Logger, conns: map[string]*conn{}, local: l}
	l.s.registerTools()
	if o.Remote != nil {
		l.remote = newBridge(context.Background(), *o.Remote)
		if l.remote.o.Logger == nil {
			l.remote.o.Logger = o.Logger
		}
		l.remote.client = sdk.NewClient(&sdk.Implementation{Name: "openbase-mcp-local", Version: version.Version}, &sdk.ClientOptions{Capabilities: appsClientCaps()})
	}
	l.srv = sdk.NewServer(&sdk.Implementation{Name: "openbase", Title: "OpenBase", Version: version.Version}, &sdk.ServerOptions{Instructions: localInstructions, Logger: o.Logger})
	for _, name := range l.order {
		t := l.tools[name]
		serves := localTools[name] || localOwn[name] || l.remote != nil
		extra := !inProfile(o.ToolProfile, name) && appsProfileTools[name]
		if !serves || (!inProfile(o.ToolProfile, name) && !extra) {
			continue
		}
		if name == "session_create" {
			t.t.InputSchema = withWhere(t.t.InputSchema.(*jsonschema.Schema))
		}
		if name == "handoff" {
			t.t.InputSchema = withLocalHandoff(t.t.InputSchema.(*jsonschema.Schema))
			tt := *t.t
			tt.Description = "Open the page in a browser window on this machine's screen so the person can log in, solve a CAPTCHA or approve something; the call returns when they press Done (or close the window, or the timeout passes) and the session keeps their cookies and storage. On a server session (session_create where:\"remote\") it creates a live-view link instead; then call wait_for_human."
			t.t = &tt
		}
		if name == "live_view" {
			tt := *t.t
			tt.Description = "Get a link where a person on this machine watches the session's active tab live (watch only; it follows tab switches). Use it when the person wants to see what the agent does in the headless browser. For them to take over, use handoff. On a server session it returns the server's live-view links."
			t.t = &tt
		}
		if extra {
			// Listed only to clients that draw views (forClient).
			tt := *t.t
			tt.Meta = maps.Clone(tt.Meta)
			tt.Meta[appsExtraKey] = true
			l.srv.AddTool(&tt, l.handler(name))
			continue
		}
		l.listed[name] = true
		l.srv.AddTool(listed(o.ToolProfile, t.t), l.handler(name))
	}
	if o.ToolProfile != ProfileCore {
		// The core profile leaves it out (unlisted still answers it): every
		// result already ends with the mode that served it.
		sdk.AddTool(l.srv, localStatusTool(), l.status)
		l.listed[localStatusName] = true
	}
	addApps(l.srv)
	addAppTools(l.srv, l)
	l.srv.AddReceivingMiddleware(recovering(o.Logger), appsListing, granting(func(*sdk.CallToolRequest) string { return l.grant }), l.unlisted, aliasing(l.s.toolProps))
	return l, nil
}

// Local serves the MCP tools on this machine's browser (local and auto
// modes). It answers initialize at once: the browser starts on the first
// page call. It returns when the MCP client disconnects, ending this
// connection's browser context.
func Local(ctx context.Context, o LocalOptions) error {
	l, err := newLocal(o)
	if err != nil {
		return err
	}
	defer l.close()
	if o.Local == nil {
		o.Local = &sdk.StdioTransport{}
	}
	ss, err := l.srv.Connect(ctx, o.Local, nil)
	if err != nil {
		return err
	}
	return ss.Wait()
}

// withLocalHandoff adds handoff's local arguments.
func withLocalHandoff(s *jsonschema.Schema) *jsonschema.Schema {
	c := *s
	c.Properties = maps.Clone(s.Properties)
	if c.Properties == nil {
		c.Properties = map[string]*jsonschema.Schema{}
	}
	c.Required = nil
	c.Properties["url"] = &jsonschema.Schema{Type: "string", Description: "local: the page to open in the window (default the current page)"}
	c.Properties["timeoutSeconds"] = &jsonschema.Schema{Type: "integer", Description: "local: how long to wait for the person (default 600, at most 3600)"}
	c.Properties["login"] = &jsonschema.Schema{Type: "string", Pattern: "^[a-z0-9][a-z0-9_-]{0,39}$",
		Description: "local: save what the person hands back (cookies, storage) as this saved login, so later sessions start signed in (session_create login)"}
	return &c
}

// errLocalFile refuses a local file.
var errLocalFile = errors.New("local files (file: URLs) are not opened, because a page could steer the agent into reading private files: serve the folder over http://localhost and open that, or the person can set OPENBASE_LOCAL_FILES=true in this MCP server's env")

// fileRefused refuses a URL that reads a local file, unless the person
// allowed them. A page that steers the agent could otherwise have it read
// anything the person can, saved logins included. Web pages cannot open
// local files themselves (Chrome blocks their links, redirects and scripts),
// so checking the URLs the tools are given is enough.
func (l *localSide) fileRefused(raw string) error {
	if !l.o.Files && navpolicy.LocalFile(raw) {
		return errLocalFile
	}
	return nil
}

// handoff gives the local session to the person in a window on this
// machine's screen and takes it back, with their cookies and storage.
func (l *localSide) handoff(ctx context.Context, in map[string]any) (string, error) {
	if u, _ := in["url"].(string); u != "" {
		if err := l.fileRefused(u); err != nil {
			return "", err
		}
	}
	b, notes, err := l.browser(ctx, "")
	if err != nil {
		return "", err
	}
	_, _, current, _ := b.Page(ctx, "")
	target := current
	if u, _ := in["url"].(string); u != "" {
		target = u
		if !strings.Contains(u, "://") {
			target = "https://" + u
		}
	}
	if target == "" || strings.HasPrefix(target, "about:") {
		return "", errors.New("the session has no page to hand over: pass url, or navigate first")
	}
	timeout := 10 * time.Minute
	if n, ok := in["timeoutSeconds"].(float64); ok && n > 0 {
		timeout = min(time.Duration(n)*time.Second, time.Hour)
	}
	list, err := b.StateCookies(ctx)
	if err != nil {
		return "", err
	}
	l.mu.Lock()
	client, found := l.client, l.found
	l.mu.Unlock()
	w, err := onscreen.Open(ctx, client, l.o.Profile, found.Path, l.o.Logger)
	if err != nil {
		return "", err
	}
	defer w.Close(ctx)
	res, err := w.Handoff(ctx, onscreen.HandoffOptions{URL: target, State: browser.State{Cookies: list, Origins: b.LocalStorage(ctx)},
		Timeout: timeout, TestClick: os.Getenv("OPENBASE_TEST_CLICK")})
	if err != nil {
		return "", fmt.Errorf("handoff: %w", err)
	}
	if err := b.SetStateCookies(ctx, res.State.Cookies, true); err != nil {
		return "", fmt.Errorf("take back the window's cookies: %w", err)
	}
	_, active := b.Tabs()
	if active == "" {
		if active, err = b.NewTab(ctx, "about:blank"); err != nil {
			return "", err
		}
	}
	if err := b.RestoreLocalStorage(ctx, active, res.State.Origins); err != nil {
		return "", fmt.Errorf("take back the window's storage: %w", err)
	}
	back := res.URL
	if back == "" || strings.HasPrefix(back, "about:") || l.fileRefused(back) != nil {
		back = target
	}
	if _, err := b.Navigate(ctx, active, back, 30*time.Second); err != nil {
		return "", err
	}
	how := map[string]string{"done": "the person pressed Done", "closed": "the person closed the window",
		"timeout": "no one pressed Done within " + timeout.String() + "; what the window held is taken back anyway", "handback": "handed back"}[res.How]
	_, title, now, _ := b.Page(ctx, active)
	return joinLines(strings.Join(notes, "\n"), fmt.Sprintf("Handed back after %s (%s). The session kept the window's %d cookie(s); take a new snapshot (refs from before are stale).\nNow at %s (%s)",
		res.Waited.Round(time.Second), how, len(res.State.Cookies), now, title)), nil
}

// saveLogin writes what changed in the session's cookies and storage to its
// saved login, when it has one. It returns a note for the result the first
// time the login is saved unencrypted. A failure is logged: the call it
// follows succeeded.
func (l *localSide) saveLogin() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.saveLoginLocked()
}

func (l *localSide) saveLoginLocked() string {
	if l.sync == nil || l.b == nil || !l.b.Alive() {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	note, err := l.sync.Save(ctx, l.b)
	if err != nil {
		l.o.Logger.Warn("save the session's login", "err", err)
	}
	return note
}

// withWhere adds session_create's where argument.
func withWhere(s *jsonschema.Schema) *jsonschema.Schema {
	c := *s
	c.Properties = maps.Clone(s.Properties)
	if c.Properties == nil {
		c.Properties = map[string]*jsonschema.Schema{}
	}
	c.Properties["login"] = &jsonschema.Schema{Type: "string", Pattern: "^[a-z0-9][a-z0-9_-]{0,39}$",
		Description: "local: a saved login on this machine (lowercase name). The session starts signed in with its cookies and storage and writes back what changes, so logins outlast this connection; other agents that name it share them. Default: OPENBASE_LOCAL_LOGIN, else none (the session starts empty)"}
	c.Properties["where"] = &jsonschema.Schema{Type: "string", Enum: []any{"local", "remote"},
		Description: "local (default): a fresh browser context in this machine's browser; the other arguments are server settings and apply only to remote. remote: a session on the OpenBase server configured for this MCP server (OPENBASE_URL); without one, or when it does not answer, the session is local and the result says why"}
	return &c
}

// close ends the connection's browser context and its lease on the browser.
func (l *localSide) close() {
	l.opening <- struct{}{} // a call that opens the browser ends first
	defer func() { <-l.opening }()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.live != nil {
		l.live.close()
		l.live = nil
	}
	l.saveLoginLocked()
	if l.b != nil {
		l.b.Close()
		l.b = nil
	}
	if l.client != nil {
		l.client.Close()
		l.client = nil
	}
	if l.remote != nil {
		l.remote.mu.Lock()
		if l.remote.remote != nil {
			_ = l.remote.remote.Close()
		}
		l.remote.mu.Unlock()
	}
}

const (
	localModeLine = "mode: local (this machine's browser)"
	modeMetaKey   = "openbase"
)

func (l *localSide) remoteLine() string {
	return "mode: remote (OpenBase server at " + l.o.Remote.BaseURL + ")"
}

// stamp adds the mode that served a result: a last line (none when line is
// empty) and _meta.openbase.mode.
func stamp(res *sdk.CallToolResult, mode, line string) *sdk.CallToolResult {
	if res == nil {
		res = &sdk.CallToolResult{}
	}
	if line != "" {
		res.Content = append(res.Content, &sdk.TextContent{Text: line})
	}
	meta := sdk.Meta{}
	maps.Copy(meta, res.Meta)
	ob := map[string]any{}
	if m, ok := meta[modeMetaKey].(map[string]any); ok {
		maps.Copy(ob, m)
	}
	ob["mode"] = mode
	meta[modeMetaKey] = ob
	res.Meta = meta
	return res
}

func (l *localSide) handler(name string) sdk.ToolHandler {
	return func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		args := req.Params.Arguments
		switch {
		case localOwn[name]:
			return l.own(ctx, req, name, args), nil
		case localTools[name]:
			l.mu.Lock()
			remote := l.onRemote
			l.mu.Unlock()
			if remote {
				return l.forward(ctx, req, name, args), nil
			}
			return l.run(ctx, req, name, args), nil
		}
		return l.forward(ctx, req, name, args), nil
	}
}

// run serves a page tool with the server's handler on the local browser.
func (l *localSide) run(ctx context.Context, req *sdk.CallToolRequest, name string, args json.RawMessage) *sdk.CallToolResult {
	k := &call{s: l.s, c: l.conn, project: l.conn.project, req: req, tool: name, driving: drives(name, args)}
	run := ctx
	if k.driving {
		// While a person holds the browser, driving calls are refused, and
		// one that runs when they take control stops (as on the server).
		c, changed := l.control()
		if c.Holder == store.HolderHuman {
			hic := &humanInControl{session: localSessionID, ctl: c}
			out := stamp(toolText(true, hic.Error()), ModeLocal, localModeLine)
			out.StructuredContent = hic.structured()
			return out
		}
		var halt context.CancelCauseFunc
		run, halt = context.WithCancelCause(ctx)
		defer halt(nil)
		go func() {
			for {
				select {
				case <-run.Done():
					return
				case <-changed:
				}
				var c store.Control
				c, changed = l.control()
				if c.Holder == store.HolderHuman {
					halt(&humanInControl{session: localSessionID, ctl: c})
					return
				}
			}
		}()
	}
	started := time.Now()
	l.noteStep(name, nil, started)
	res, err := l.tools[name].run(run, k, args)
	var hic *humanInControl
	if cause := context.Cause(run); err != nil && errors.As(cause, &hic) {
		err = hic
	}
	ok := err == nil
	l.noteStep(name, &ok, started)
	if n := l.annotationNote(); n != "" {
		k.notes = append(k.notes, n)
	}
	if k.driving || name == "evaluate" {
		if n := l.saveLogin(); n != "" {
			k.notes = append(k.notes, n)
		}
	}
	// What became of requests held earlier (decided by the person, or
	// timed out) comes first.
	notes := withHoldNotes(l.s.holdNotes(ctx, k), strings.Join(k.notes, "\n"))
	out := &sdk.CallToolResult{}
	if err != nil {
		out.IsError = true
		out.Content = []sdk.Content{&sdk.TextContent{Text: joinLines(notes, l.describe(err))}}
		if errors.As(err, &hic) {
			out.StructuredContent = hic.structured()
		}
	} else {
		if t := joinLines(notes, res.text); t != "" {
			out.Content = append(out.Content, &sdk.TextContent{Text: t})
		}
		for _, img := range res.images {
			out.Content = append(out.Content, &sdk.ImageContent{Data: img.data, MIMEType: img.mime})
		}
	}
	l.mu.Lock()
	line := ""
	if out.IsError || !l.stamped {
		line = localModeLine
	}
	l.stamped = true
	l.mu.Unlock()
	out = stamp(out, ModeLocal, line)
	out.Meta[modeMetaKey].(map[string]any)["sessionId"] = localSessionID
	return out
}

func joinLines(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "\n" + b
}

// describe explains a failed local call.
func (l *localSide) describe(err error) string {
	var nf *local.NotFoundError
	switch {
	case errors.As(err, &nf):
		return "the local browser cannot start: " + nf.Error()
	case errors.Is(err, browser.ErrClosed):
		return "the local browser closed during the call (it exited, crashed or stopped answering); the next call starts it again, without the earlier tabs"
	}
	msg, hint := describe(err), ""
	if strings.Contains(msg, "ERR_CONNECTION_REFUSED") {
		hint = " (nothing is listening there on this machine: start the server, or check the port)"
	}
	return strings.Replace(msg, browser.TunnelHint, hint, 1)
}

// browser returns the connection's browser, starting the daemon, the
// browser and the connection's browser context as needed. notes say what
// happened on the way (a browser that had to start again).
func (l *localSide) browser(ctx context.Context, id string) (*browser.Browser, []string, error) {
	if id != "" && id != localSessionID {
		return nil, nil, fmt.Errorf("local mode has one session per connection, %q: leave out sessionId (session_create where:\"remote\" starts a session on an OpenBase server)", localSessionID)
	}
	asked := time.Now()
	select {
	case l.opening <- struct{}{}:
		defer func() { <-l.opening }()
	case <-ctx.Done():
		return nil, nil, context.Cause(ctx)
	}
	// A try that failed while this call waited its turn answers it too. When
	// the browser does not start, calls that each tried again would wait for
	// all the ones before them: hundreds of calls hung for half an hour.
	if l.startErr != nil && l.startErrAt.After(asked) {
		return nil, nil, l.startErr
	}
	open, cancel := context.WithTimeout(ctx, openWait)
	defer cancel()
	b, notes, err := l.openBrowser(open)
	l.startErr = nil
	if err != nil && ctx.Err() == nil { // not a caller that gave up
		l.startErr, l.startErrAt = err, time.Now()
	}
	return b, notes, err
}

// openWait bounds opening the browser: the daemon may have to replace a
// frozen browser and start another.
var openWait = 90 * time.Second

// openBrowser is browser's work, for one call at a time (opening is held).
// It does not hold mu while it waits for the daemon and the browser: other
// calls, and what they need mu for, would hang with it. Only the holder of
// opening replaces b and client.
func (l *localSide) openBrowser(ctx context.Context) (*browser.Browser, []string, error) {
	l.mu.Lock()
	if l.b != nil && l.b.Alive() {
		defer l.mu.Unlock()
		return l.b, nil, nil
	}
	old, client, hold, safe, login := l.b, l.client, l.hold, l.safe, l.login
	l.b, l.hold, l.eff, l.sync = nil, "", nil, nil
	l.mu.Unlock()
	var notes []string
	if old != nil {
		old.Close()
		notes = append(notes, "The local browser had closed (it exited or crashed) and started again in a fresh browser context: the earlier tabs, cookies and storage are gone.")
	}
	found, err := local.Find()
	if err != nil {
		return nil, nil, err
	}
	var rep local.Reply
	for attempt := 0; ; attempt++ {
		if client == nil || !client.Alive() {
			c, err := local.Dial(ctx, local.ClientOptions{Dir: l.o.Dir, Spawn: l.o.Spawn, Progress: func(msg string) { l.o.Logger.Info(msg) }})
			if err != nil {
				return nil, nil, err
			}
			client = c
			l.mu.Lock()
			l.client = c
			l.mu.Unlock()
		}
		rep, err = client.LeaseOffscreen(ctx, l.o.Profile, l.o.Headed, l.o.Offscreen, found.Path)
		if err == nil {
			break
		}
		// A daemon that went away (it was idle, or killed) is started
		// again once.
		if client.Alive() || attempt > 0 {
			return nil, nil, err
		}
	}
	b, err := browser.ConnectContext(ctx, localSessionID, rep.Endpoint, l.o.Logger, browser.WithFrames)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to the local browser: %w", err)
	}
	if hold != "" && client.Alive() {
		_, _ = client.Safe(ctx, &local.SafeRequest{Do: "disable", Hold: hold})
	}
	// The daemon holds every browser context as the person's policy says;
	// the session claims its own, made stricter by its safeActions, before
	// the first page call.
	sr, err := client.Safe(ctx, &local.SafeRequest{Do: "enable", Profile: l.o.Profile, Context: b.BrowserContext(), Session: localSessionID, Owner: "MCP client (openbase mcp, pid " + strconv.Itoa(os.Getpid()) + ")", Settings: safe})
	if err != nil {
		b.Close()
		_ = client.Release(ctx, l.o.Profile)
		return nil, nil, fmt.Errorf("safe-action mode could not start, so the session did not start: %w", err)
	}
	var ls *logins.Sync
	if login != "" {
		ls = &logins.Sync{Dir: l.o.Dir, Name: login}
		note, err := ls.Restore(ctx, b)
		if err != nil {
			_, _ = client.Safe(ctx, &local.SafeRequest{Do: "disable", Hold: sr.Hold})
			b.Close()
			_ = client.Release(ctx, l.o.Profile)
			return nil, nil, err
		}
		notes = append(notes, note)
	}
	if rep.Note != "" {
		notes = append(notes, rep.Note)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hold, l.eff, l.safeNotes, l.sync = sr.Hold, sr.Settings, sr.Notes, ls
	l.b, l.lease, l.found = b, rep, found
	return b, notes, nil
}

// endLocal closes the connection's browser context and releases its lease.
func (l *localSide) endLocal(ctx context.Context) bool {
	l.opening <- struct{}{} // not while a call opens the browser
	defer func() { <-l.opening }()
	l.mu.Lock()
	defer l.mu.Unlock()
	had := l.b != nil
	l.saveLoginLocked()
	l.sync = nil
	l.dropHold(ctx)
	if l.b != nil {
		l.b.Close()
		l.b = nil
	}
	l.releaseLease(ctx)
	if l.ctl.Holder != store.HolderAgent {
		// A new session starts with the agent in control.
		l.ctl = store.Control{Holder: store.HolderAgent}
		close(l.ctlChanged)
		l.ctlChanged = make(chan struct{})
	}
	return had
}

// releaseLease ends the connection's lease on the local browser, so the
// daemon closes the browser once no session uses it: when a session ends,
// and when one fails to start after its lease. Called with l.mu held.
func (l *localSide) releaseLease(ctx context.Context) {
	if l.client != nil && l.client.Alive() {
		_ = l.client.Release(ctx, l.o.Profile)
	}
}

// forward serves a tool on the server: a server-only tool, or a page tool
// while the connection uses a server session.
func (l *localSide) forward(ctx context.Context, req *sdk.CallToolRequest, name string, args json.RawMessage) *sdk.CallToolResult {
	if l.remote == nil {
		return stamp(toolText(true, l.needsServer(name)), ModeLocal, localModeLine)
	}
	res, err := l.callRemote(ctx, req, name, args)
	if err != nil {
		msg := fmt.Sprintf("%s needs an OpenBase server", name)
		if why := RemoteOnly[name]; why != "" {
			msg += " (" + why + ")"
		}
		msg += fmt.Sprintf(", and the one at %s did not answer: %v. Start it (openbase up), or the tunnel or VPN that reaches it, or fix OPENBASE_URL; this machine's browser keeps serving the page tools meanwhile.", l.o.Remote.BaseURL, err)
		return stamp(toolText(true, msg), ModeRemote, l.remoteLine())
	}
	personLink(ctx, l.o.Remote.BaseURL, name, res)
	return stamp(res, ModeRemote, l.remoteLine())
}

// needsServer explains a server-only tool called with no server configured.
func (l *localSide) needsServer(name string) string {
	why := RemoteOnly[name]
	if why == "" {
		why = "it is not one of the page tools local mode serves"
	}
	how := "configure a server for this MCP server: set OPENBASE_URL and OPENBASE_API_KEY in its env (or run openbase up on this machine)"
	if l.o.Mode == ModeLocal {
		how = "remove OPENBASE_MODE=local (or set OPENBASE_MODE=remote) and " + how
	}
	return fmt.Sprintf("%s needs an OpenBase server: %s. Local mode serves the page tools on this machine's browser (openbase_status lists them). To get %s, %s; with OPENBASE_MODE=remote every tool runs on the server.", name, why, name, how)
}

// callRemote calls a tool on the server, connecting first if needed, within
// bridgeFirstWait when it has to connect.
func (l *localSide) callRemote(ctx context.Context, req *sdk.CallToolRequest, name string, args json.RawMessage) (*sdk.CallToolResult, error) {
	br := l.remote
	br.mu.Lock()
	br.local = req.Session
	remote := br.remote
	br.mu.Unlock()
	br.setOwner(req.Session)
	if remote == nil {
		cctx, cancel := context.WithTimeout(ctx, bridgeFirstWait)
		var err error
		remote, err = br.connect(cctx)
		cancel()
		if err != nil {
			return nil, err
		}
	}
	p := &sdk.CallToolParams{Name: name, Arguments: args}
	if name == "session_create" && br.o.Exit != "" {
		a, err := withDefaultExit(args, br.o.Exit)
		if err != nil {
			return toolText(true, err.Error()), nil
		}
		p.Arguments = a
	}
	if tok := req.Params.GetProgressToken(); tok != nil {
		p.Meta = sdk.Meta{"progressToken": tok}
	}
	res, err := br.callRemote(ctx, remote, p)
	if err == nil && res != nil {
		if g := viewGrantOf(res.Meta); g != "" {
			l.mu.Lock()
			l.remoteGrant = g
			l.mu.Unlock()
		}
	}
	return res, err
}

// unlisted answers a call to a tool this connection does not list: a
// server tool with no server configured gets the reason and the fix; with a
// server, any other name goes to it.
func (l *localSide) unlisted(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		if method != "tools/call" {
			return next(ctx, method, req)
		}
		cr, ok := req.(*sdk.CallToolRequest)
		if !ok || cr.Params == nil || l.listed[cr.Params.Name] || appToolNames[cr.Params.Name] || appsOnlyTools[cr.Params.Name] || appsProfileTools[cr.Params.Name] {
			return next(ctx, method, req)
		}
		name := cr.Params.Name
		if name == localStatusName {
			res, _, err := l.status(ctx, cr, struct{}{})
			return res, err
		}
		if t := l.tools[name]; t != nil && (localTools[name] || localOwn[name]) {
			// Left out of the browse profile: it still answers by name.
			return l.handler(name)(ctx, cr)
		}
		if l.remote != nil {
			return l.forward(ctx, cr, name, cr.Params.Arguments), nil
		}
		if _, known := RemoteOnly[name]; known || l.tools[name] != nil {
			return stamp(toolText(true, l.needsServer(name)), ModeLocal, localModeLine), nil
		}
		return next(ctx, method, req)
	}
}

// own serves the session tools in local mode.
func (l *localSide) own(ctx context.Context, req *sdk.CallToolRequest, name string, args json.RawMessage) *sdk.CallToolResult {
	var in map[string]any
	_ = json.Unmarshal(args, &in)
	l.mu.Lock()
	onRemote := l.onRemote
	l.mu.Unlock()
	switch name {
	case "session_create":
		where, _ := in["where"].(string)
		delete(in, "where")
		note := ""
		switch where {
		case "", ModeLocal:
		case ModeRemote:
			if l.remote == nil {
				note = "No OpenBase server is configured for this MCP server (set OPENBASE_URL and OPENBASE_API_KEY in its env, or run openbase up), so this session is local."
				break
			}
			raw, _ := json.Marshal(in)
			res, err := l.callRemote(ctx, req, name, raw)
			if err == nil {
				if !res.IsError {
					l.mu.Lock()
					l.onRemote = true
					l.stamped = false
					l.mu.Unlock()
					l.endLocal(ctx)
				}
				return stamp(res, ModeRemote, l.remoteLine())
			}
			note = fmt.Sprintf("The OpenBase server at %s did not answer (%v), so this session is local.", l.o.Remote.BaseURL, err)
		default:
			return stamp(toolText(true, "where must be local or remote"), ModeLocal, localModeLine)
		}
		safe, err := localSafe(in["safeActions"])
		if err != nil {
			return stamp(toolText(true, err.Error()), ModeLocal, localModeLine)
		}
		delete(in, "safeActions")
		login := l.o.Login
		if v, ok := in["login"]; ok {
			login, _ = v.(string)
			if err := logins.Valid(login); err != nil {
				return stamp(toolText(true, "login: "+err.Error()), ModeLocal, localModeLine)
			}
		}
		delete(in, "login")
		l.mu.Lock()
		l.onRemote = false
		l.mu.Unlock()
		replaced := l.endLocal(ctx)
		l.mu.Lock()
		l.safe, l.login = safe, login
		l.mu.Unlock()
		b, notes, err := l.browser(ctx, "")
		if err != nil {
			return stamp(toolText(true, joinLines(note, l.describe(err))), ModeLocal, localModeLine)
		}
		_ = b
		var ignored []string
		for k := range in {
			ignored = append(ignored, k)
		}
		slices.Sort(ignored)
		text := fmt.Sprintf("session %s started: %s", localSessionID, l.describeBrowser())
		if replaced {
			text += "\nthe previous local session ended: its tabs are closed"
			if login == "" {
				text += ", and its cookies and storage are gone"
			}
		}
		if login != "" {
			text += "\nlogin: " + login + " (cookies and storage are saved on this machine after each action and when the session ends)"
		}
		l.mu.Lock()
		eff, safeNotes := l.eff, l.safeNotes
		l.mu.Unlock()
		if eff != nil {
			text += "\n" + safeLine(eff)
		}
		for _, n := range safeNotes {
			text += "\nnot applied: " + n
		}
		if len(ignored) > 0 {
			text += "\nnot applied locally (server settings; pass where: \"remote\" to use them): " + strings.Join(ignored, ", ")
		}
		return l.localResult(joinLines(joinLines(note, strings.Join(notes, "\n")), text))
	case "session_release":
		if onRemote {
			res := l.forward(ctx, req, name, args)
			l.mu.Lock()
			l.onRemote = false
			l.mu.Unlock()
			return res
		}
		had := l.endLocal(ctx)
		l.mu.Lock()
		login := l.login
		l.safe, l.login = nil, l.o.Login
		l.mu.Unlock()
		if !had {
			return l.localResult("no local session is open; the next page call starts one")
		}
		if login != "" {
			return l.localResult("session local released: its tabs are closed, and its cookies and storage are saved in login " + login + "; the next page call starts a new session")
		}
		return l.localResult("session local released: its tabs, cookies and storage are gone; the next page call starts a new one")
	case "handoff":
		if onRemote {
			delete(in, "url")
			delete(in, "timeoutSeconds")
			delete(in, "login")
			raw, _ := json.Marshal(in)
			return l.forward(ctx, req, name, raw)
		}
		keep, _ := in["login"].(string)
		if keep != "" {
			if err := logins.Valid(keep); err != nil {
				return stamp(toolText(true, "login: "+err.Error()), ModeLocal, localModeLine)
			}
		}
		text, err := l.handoff(ctx, in)
		if err != nil {
			return stamp(toolText(true, l.describe(err)), ModeLocal, localModeLine)
		}
		l.mu.Lock()
		if keep != "" && (l.sync == nil || l.sync.Name != keep) && l.b != nil {
			// From now on the session writes to this login; the first save
			// writes everything the window handed back.
			l.login, l.sync = keep, &logins.Sync{Dir: l.o.Dir, Name: keep}
		}
		login := ""
		if l.sync != nil {
			login = l.sync.Name
		}
		l.mu.Unlock()
		if login != "" {
			text = joinLines(text, "Saved in login "+login+": later sessions that name it (session_create login:\""+login+"\", or OPENBASE_LOCAL_LOGIN) start signed in.")
			text = joinLines(text, l.saveLogin())
		} else {
			text += "\nThese cookies last until the session ends; pass login:\"<name>\" to handoff to keep them for later sessions and other agents."
		}
		return l.localResult(text)
	case "live_view":
		if onRemote {
			return l.forward(ctx, req, name, args)
		}
		// Before liveView, which opens the browser: asking about a session
		// that has ended must not start one.
		var in controlIn
		_ = json.Unmarshal(args, &in)
		if err := localSession(in.SessionID); err != nil {
			return stamp(toolText(true, err.Error()), ModeLocal, localModeLine)
		}
		text, err := l.liveView(ctx, appsReq(req))
		if err != nil {
			return stamp(toolText(true, l.describe(err)), ModeLocal, localModeLine)
		}
		return l.localResult(text)
	case "wait_for_human", "control_state", "annotations":
		if onRemote {
			return l.forward(ctx, req, name, args)
		}
		switch name {
		case "wait_for_human":
			return l.waitForHuman(ctx, req, args)
		case "control_state":
			var in controlIn
			_ = json.Unmarshal(args, &in)
			if err := localSession(in.SessionID); err != nil {
				return stamp(toolText(true, err.Error()), ModeLocal, localModeLine)
			}
			c, _ := l.control()
			return l.localResult(controlLine(c))
		}
		return l.annotations(ctx, args)
	case "session_info", "sessions_list":
		if onRemote {
			return l.forward(ctx, req, name, args)
		}
		l.mu.Lock()
		b := l.b
		l.mu.Unlock()
		if b == nil || !b.Alive() {
			return l.localResult("no local session is open; the next page call starts one in this machine's browser")
		}
		return l.localResult(fmt.Sprintf("session %s, running: %s\n%s", localSessionID, l.describeBrowser(), tabList(ctx, b)))
	}
	return stamp(toolText(true, "unknown tool "+name), ModeLocal, localModeLine)
}

func (l *localSide) localResult(text string) *sdk.CallToolResult {
	res := stamp(toolText(false, text), ModeLocal, localModeLine)
	l.mu.Lock()
	l.stamped = true
	l.mu.Unlock()
	res.Meta[modeMetaKey].(map[string]any)["sessionId"] = localSessionID
	return res
}

// describeBrowser says which browser the session runs in.
func (l *localSide) describeBrowser() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	mode := "headless"
	if l.lease.Headed {
		mode = "headed"
	}
	if l.lease.Offscreen {
		mode = "headed, off-screen"
	}
	text := fmt.Sprintf("%s on this machine (%s, %s, profile %s), in a browser context of its own: other sessions on this machine do not see its tabs", l.found.Kind, l.found.Path, mode, l.o.Profile)
	if l.sync != nil {
		return text + "; its cookies and storage are kept in saved login " + l.sync.Name + ", which other sessions that name it share"
	}
	return text + ", cookies or storage"
}

const localStatusName = statusName

func localStatusTool() *sdk.Tool {
	return &sdk.Tool{
		Name:        localStatusName,
		Title:       "OpenBase status",
		Description: "Say which mode serves the tools (local: this machine's browser; remote: an OpenBase server) and why, the local browser and its daemon, and whether the configured server answers.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true},
	}
}

// status answers openbase_status in local and auto modes.
func (l *localSide) status(ctx context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
	var sb strings.Builder
	fmt.Fprintf(&sb, "mode: %s, %s\n", ModeLocal, l.o.Why)
	l.mu.Lock()
	onRemote := l.onRemote
	b := l.b
	l.mu.Unlock()
	if onRemote {
		sb.WriteString("this connection's page tools use a server session (session_create where:\"remote\") until session_release\n")
	}
	sb.WriteString("\nlocal:\n")
	if f, err := local.Find(); err != nil {
		fmt.Fprintf(&sb, "  browser: none: %v\n", err)
	} else {
		fmt.Fprintf(&sb, "  browser: %s (%s)\n", f.Path, f.Kind)
	}
	mode := "headless"
	if l.o.Headed {
		mode = "headed"
	}
	if l.o.Offscreen {
		mode = "headed, off-screen"
	}
	fmt.Fprintf(&sb, "  profile: %s (%s), %s\n", l.o.Profile, local.ProfileDir(l.o.Dir, l.o.Profile), mode)
	l.mu.Lock()
	login := l.login
	l.mu.Unlock()
	if login != "" {
		fmt.Fprintf(&sb, "  login: %s (%s), saved after each action\n", login, logins.Path(l.o.Dir, login))
	} else {
		sb.WriteString("  login: none (cookies last for the session; session_create login:\"<name>\" keeps them)\n")
	}
	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	c, err := local.Dial(sctx, local.ClientOptions{Dir: l.o.Dir, NoSpawn: true})
	if err == nil {
		st, serr := c.Status(sctx)
		c.Close()
		if serr == nil {
			v := "openbase " + st.Version
			if st.Protocol == 0 {
				v = "from an openbase before daemons could hand over to a newer one (run openbase browser status)"
			} else if st.Retiring {
				v += ", handing over to a newer openbase"
			}
			fmt.Fprintf(&sb, "  daemon: running, pid %d, %s, %d clients, socket %s\n", st.Pid, v, st.Clients-1, st.Socket)
			for _, in := range st.Browsers {
				fmt.Fprintf(&sb, "  browser process: profile %s, pid %d, %d sessions, up %s\n", in.Profile, in.Pid, in.Leases, time.Since(in.Since).Round(time.Second))
			}
		}
	} else {
		sb.WriteString("  daemon: not running (the first page call starts it; it exits when no session needs it)\n")
	}
	cancel()
	if b != nil && b.Alive() {
		tabs, _ := b.Tabs()
		fmt.Fprintf(&sb, "  this session: open, %d tabs\n", len(tabs))
	} else {
		sb.WriteString("  this session: not started\n")
	}
	fmt.Fprintf(&sb, "  tools: %d served locally\n", len(l.listedWhere(func(n string) bool { return localTools[n] || localOwn[n] })))
	sb.WriteString("\nremote:\n")
	if l.remote == nil {
		if l.o.Mode == ModeLocal {
			sb.WriteString("  not used (OPENBASE_MODE=local)\n")
		} else {
			sb.WriteString("  none configured: set OPENBASE_URL and OPENBASE_API_KEY in this MCP server's env (or run openbase up) for server-only tools and session_create where:\"remote\"; OPENBASE_MODE=remote uses the server for everything\n")
		}
	} else {
		fmt.Fprintf(&sb, "  server: %s\n", l.o.Remote.BaseURL)
		cctx, cancel := context.WithTimeout(ctx, bridgeFirstWait)
		l.remote.mu.Lock()
		connected := l.remote.remote != nil
		l.remote.mu.Unlock()
		var rerr error
		if !connected {
			_, rerr = l.remote.connect(cctx)
		}
		cancel()
		if rerr != nil {
			fmt.Fprintf(&sb, "  not reachable: %v; server-only tools fail until it answers, and session_create where:\"remote\" falls back to this machine's browser\n", rerr)
		} else {
			sb.WriteString("  reachable\n")
		}
		fmt.Fprintf(&sb, "  tools: %d forwarded to it\n", len(l.listedWhere(func(n string) bool { return !localTools[n] && !localOwn[n] })))
	}
	l.mu.Lock()
	l.stamped = !onRemote
	l.mu.Unlock()
	return stamp(toolText(false, strings.TrimRight(sb.String(), "\n")), ModeLocal, localModeLine), nil, nil
}

func (l *localSide) listedWhere(f func(string) bool) []string {
	var out []string
	for n := range l.listed {
		if f(n) {
			out = append(out, n)
		}
	}
	return out
}

// saveShot stores a screenshot under the local state directory.
func (l *localSide) saveShot(img []byte, format string) (string, error) {
	dir := filepath.Join(l.o.Dir, "screenshots")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	ext := strings.Replace(format, "jpeg", "jpg", 1)
	p := filepath.Join(dir, time.Now().UTC().Format("20060102-150405.000")+"."+ext)
	return p, safefile.Create(p, img, 0o600)
}
