// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Dialer resolves a running session to its agent's browser CDP endpoint
// (ws://...) and the bearer token for it.
type Dialer func(ctx context.Context, sessionID string) (endpoint, token string, err error)

// Driver keeps one browser connection per session, shared by every MCP client
// working on that session.
type Driver struct {
	dial   Dialer
	logger *slog.Logger
	mu     sync.Mutex
	open   map[string]*Browser
	// shim is when connections install the WebMCP polyfill (webmcp.go).
	shim ShimMode
	// activity receives what happens in sessions' browsers (OnActivity).
	activity func(session string, a Activity)
	// passkeyGate decides who answers passkey requests (OnPasskey).
	passkeyGate PasskeyGate
}

// Activity is something that happened in a session's browser, for its
// activity stream: an agent's pointer input, a navigation, a tab or a
// dialog. Type is the event type; Data its fields.
type Activity struct {
	Type string
	Data map[string]any
}

// OnActivity sets where the driver sends browser activity. fn must not
// block: it runs on the browser connection's reader. Set it before the
// first Get.
func (d *Driver) OnActivity(fn func(session string, a Activity)) { d.activity = fn }

// NewDriver returns a driver that connects through dial.
func NewDriver(dial Dialer, logger *slog.Logger) *Driver {
	return &Driver{dial: dial, logger: logger, open: map[string]*Browser{}}
}

// Get returns the session's browser, connecting on first use or after the
// previous connection ended.
func (d *Driver) Get(ctx context.Context, sessionID string) (*Browser, error) {
	d.mu.Lock()
	b := d.open[sessionID]
	d.mu.Unlock()
	if b != nil && b.c.alive() {
		return b, nil
	}
	endpoint, token, err := d.dial(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	var emit func(Activity)
	if fn := d.activity; fn != nil {
		emit = func(a Activity) { fn(sessionID, a) }
	}
	b, err = connectIn(ctx, sessionID, endpoint, token, d.logger, emit, false, d.shim, func(b *Browser) { b.gate = d.passkeyGate })
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if old := d.open[sessionID]; old != nil && old.c.alive() {
		b.Close()
		return old, nil
	}
	d.open[sessionID] = b
	// The connection ends when the session does, by any path (release,
	// timeout, the reaper): free it and its buffered logs then.
	go func() {
		<-b.c.done
		d.mu.Lock()
		if d.open[sessionID] == b {
			delete(d.open, sessionID)
		}
		d.mu.Unlock()
		b.Close()
	}()
	return b, nil
}

// cached reports how many sessions have a cached connection.
func (d *Driver) cached() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.open)
}

// Peek returns a session's open connection without dialing, nil when there
// is none.
func (d *Driver) Peek(sessionID string) *Browser {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.open[sessionID]
}

// Forget closes a session's connection, for example after release.
func (d *Driver) Forget(sessionID string) {
	d.mu.Lock()
	b := d.open[sessionID]
	delete(d.open, sessionID)
	d.mu.Unlock()
	if b != nil {
		b.Close()
	}
}

// Close ends every connection.
func (d *Driver) Close() {
	d.mu.Lock()
	open := d.open
	d.open = map[string]*Browser{}
	d.mu.Unlock()
	for _, b := range open {
		b.Close()
	}
}

// Tab is one page target.
type Tab struct {
	ID       string // short, stable for the connection: t1, t2...
	TargetID string
	// Opener is the page target that opened this one and that its page can
	// still script through window.opener ("" for none, or noopener).
	Opener  string
	session string
	URL     string
	Title   string
	navs    int // main-frame navigations started
	// shot is held over each screenshot of the tab: two captures at once
	// (the agent's and the live view's) can both come out at one's scale.
	shot *sync.Mutex
	// settleCtx is the isolated world Settle watches the DOM from, made
	// for document settleDoc (see docs).
	settleCtx int
	settleDoc int
	// loading is set while the main frame navigates: from the request or
	// start of a navigation until it stops loading.
	loading bool
	// unanswered is when a call last ran into its deadline with the page
	// still giving no answer (Unstick).
	unanswered    time.Time
	unansweredDoc int // docs then
	// stopped says Unstick stopped a script of the document that docs was
	// stoppedDoc for (StoppedNote).
	stopped    bool
	stoppedDoc int
	// actedAt is when Settle last saw an action end, for quiet's grace.
	actedAt time.Time
	// handler is set by an action that usually runs a page handler (a
	// click, a key press, a select): Settle waits a little longer for its
	// first DOM change, which a handler often makes from a timer.
	handler bool
	// typed is set by an action that puts text into a field (fill, type);
	// Settle sets search when that field is a search box, for the change
	// report's longer wait (searchGrace).
	typed  bool
	search bool
	// settledNavs is navs when Settle last returned (settled until a change
	// report reads it): a navigation that starts after it is waited for by
	// the change report.
	settledNavs int
	settled     bool
	dialog      *Dialog
	inflight    map[string]bool
	idleSince   time.Time
	// bodies says the tab's network log keeps response bodies (KeepBodies).
	bodies bool
	frames *frameSink
	// live gets each screencast frame while the tab is watched (Watch).
	live func(jpeg []byte, info FrameInfo)
	// refs holds what snapshots showed for each ref, to find an element
	// again after the page re-renders it.
	refs map[int64]refMeta
	// old holds refs from earlier documents of the tab: Chromium reuses
	// node IDs across documents, so such a ref may name an unrelated node.
	old map[int64]bool
	// sections holds each landmark the compact view showed whole, by its
	// content without refs, with the refs it showed; alias maps those refs
	// to the same elements on a later document whose view said the
	// landmark is the same as before (seen.go).
	sections map[string][]int64
	alias    map[int64]int64
	// busy holds one token while a call acts on the tab (see acquire).
	busy chan struct{}
	// heldSince is when the call holding busy took it.
	heldSince time.Time
	// hooks get the events of local mode's own calls (see hook).
	hooks map[string]func(json.RawMessage)
	// opened is closed when a JavaScript dialog opens; nil until a call
	// waits on it.
	opened chan struct{}
	// loaded is closed when Page.loadEventFired arrives; nil until waitLoad
	// waits on it.
	loaded chan struct{}
	// doc is the main frame's latest document request; navSeq is the
	// sequence number its navigation started at (the first request of a
	// redirect chain), for "requests since the last navigation".
	doc    *Request
	navSeq int64
	// crashed holds why the tab's renderer died, until Recover reloads it;
	// crashedAt is when.
	crashed   string
	crashedAt time.Time
	// reloaded is the URL Recover last reloaded after a crash, at
	// reloadedAt, to tell a page that crashes each time it loads.
	reloaded   string
	reloadedAt time.Time
	// unpaired counts the renderer deaths reported by one of their two
	// events whose other has not arrived yet, per event (crashTarget,
	// crashInspector); unpairedAt is when a count last grew.
	unpaired   [2]int
	unpairedAt time.Time
	// ready is closed once attaching the tab has turned its CDP domains on
	// (or failed to); nil for a tab made outside attach.
	ready chan struct{}
	// dead is closed when the renderer dies, so calls waiting on it end:
	// Chromium never answers them.
	dead chan struct{}
	// unenabled is a tab whose CDP domains could not be enabled; Recover
	// enables it after the reload.
	unenabled bool
	// pressed is whether the agent holds a mouse button down, so its moves
	// are reported as drags.
	pressed bool
	// docs counts the main frame's documents; seen is the page the next
	// change report is measured against (observe.go).
	docs int
	seen *pageState
	// oop holds the out-of-process iframes attached to the tab (oopif.go).
	oop *oopState
	// wm is the tools the page declares through WebMCP (webmcp.go).
	wm webmcpState
}

// markCrashed records a renderer crash and ends the calls waiting on the
// tab. b.mu is held.
func (t *Tab) markCrashed(reason string) {
	t.crashed, t.crashedAt = reason, time.Now()
	if t.dead != nil {
		select {
		case <-t.dead:
		default:
			close(t.dead)
		}
	}
}

// The two events Chromium sends for one renderer death.
const (
	crashTarget    = iota // Target.targetCrashed, with the termination status
	crashInspector        // Inspector.targetCrashed, on the page's session
)

// crashTwinWindow is how long after one event of a renderer death the other
// is still expected.
const crashTwinWindow = time.Minute

// crashEvent records one of the two events Chromium sends for a renderer
// death. They come in either order and, on a busy machine, far enough apart
// that a call can run in between. The first marks the tab crashed; the
// second is the same death and only adds the termination status while the
// crash is not yet handled. Marking the tab again after Recover handled the
// first would end the next call on a renderer that works. b.mu is held.
func (t *Tab) crashEvent(kind int, reason string) {
	if time.Since(t.unpairedAt) > crashTwinWindow {
		t.unpaired = [2]int{}
	}
	if other := 1 - kind; t.unpaired[other] > 0 {
		t.unpaired[other]--
		if kind == crashTarget && t.crashed != "" {
			t.crashed = reason
		}
		return
	}
	t.unpaired[kind]++
	t.unpairedAt = time.Now()
	t.markCrashed(reason)
}

// Dialog is an open JavaScript dialog.
type Dialog struct {
	Type, Message, DefaultPrompt string
}

// DialogError means a JavaScript dialog is open: the page waits for an
// answer, so nothing else can run in it until handle_dialog gives one.
type DialogError struct{ Dialog Dialog }

func (e *DialogError) Error() string {
	return fmt.Sprintf("dialog open: %s %q; call handle_dialog (accept true or false) to answer it", e.Dialog.Type, e.Dialog.Message)
}

// errDialog cancels a call that a dialog blocked.
var errDialog = errors.New("dialog opened")

// dialogGrace is how long a call made while a dialog is open may run before
// it is reported as blocked by the dialog.
const dialogGrace = 2 * time.Second

// LogEntry is one console message, uncaught exception or browser log entry.
type LogEntry struct {
	Seq    int64     `json:"seq"`
	Tab    string    `json:"tab"`
	Level  string    `json:"level"` // debug, log, info, warning, error, exception
	Text   string    `json:"text"`
	URL    string    `json:"url,omitempty"`
	Line   int       `json:"line,omitempty"`
	Source string    `json:"source,omitempty"`
	Time   time.Time `json:"time"`
}

const (
	maxLogs     = 1000
	maxRequests = 3000
)

type pendingKey struct {
	session, id string
}

// Browser is a live CDP connection to one session's Chromium.
type Browser struct {
	SessionID string
	c         *conn
	logger    *slog.Logger
	work      sync.WaitGroup
	ctx       context.Context
	cancel    context.CancelFunc

	mu       sync.Mutex
	tabs     []*Tab
	active   *Tab
	tabSeq   int
	seq      int64
	logs     []LogEntry
	logHead  int
	requests []*Request
	reqHead  int
	pending  map[pendingKey]*Request // session + requestId
	attached map[string]bool         // targets attached or being attached

	// human paces input like a person (human.go); pointer is where the
	// last move left the mouse.
	pace       atomic.Int32 // Pace: how MCP input is paced (human.go)
	rand       *rand.Rand
	pointer    point
	pointerSet bool
	emit       func(Activity)

	// browserContext, when set, is the browser context this connection
	// created for itself (ConnectContext): it sees and opens only the pages
	// of that context, and the browser disposes of it when the connection
	// closes.
	browserContext string

	// autoDialog answers JavaScript dialogs as they open (AnswerDialogs);
	// dialogs are the ones it answered.
	autoDialog *DialogAnswer
	dialogs    []DialogRecord
	dialogSeq  int64

	// overrides are the headers and user agent the connection's tabs use
	// (SetOverrides).
	overrides Overrides

	// oopif attaches tabs' out-of-process iframes (oopif.go), as decided
	// when the connection opens.
	oopif bool

	// shim is when the connection installs the WebMCP polyfill.
	shim ShimMode
	// The passkey relay (passkey.go): the CDP session of its service
	// worker and that worker's target, closed relayUp when first attached,
	// the requests this connection claimed, and who may answer them.
	relay   string
	relayID string
	relayUp chan struct{}
	claims  map[int64]*passkeyClaim
	gate    PasskeyGate
}

// note reports activity; it never blocks.
func (b *Browser) note(typ string, data map[string]any) {
	if b.emit != nil {
		b.emit(Activity{Type: typ, Data: data})
	}
}

// activate makes t the active tab, reporting a change. b.mu is held.
func (b *Browser) activate(t *Tab) {
	if b.active == t {
		return
	}
	b.active = t
	if t != nil {
		b.note("tab.activated", map[string]any{"tab": t.ID, "pageId": t.TargetID, "url": t.URL, "title": t.Title})
	}
}

func connect(ctx context.Context, sessionID, endpoint, token string, logger *slog.Logger, emit func(Activity), setup ...func(*Browser)) (*Browser, error) {
	return connectIn(ctx, sessionID, endpoint, token, logger, emit, false, ShimOff, setup...)
}

// ConnectContext connects to a browser's CDP endpoint (ws://.../devtools/
// browser/...) in a browser context of its own: the connection sees, opens
// and closes only that context's pages, so other connections to the same
// browser are not affected by it, and the browser disposes of the context,
// with its tabs, cookies and storage, when the connection closes.
func ConnectContext(ctx context.Context, sessionID, endpoint string, logger *slog.Logger, setup ...func(*Browser)) (*Browser, error) {
	return connectIn(ctx, sessionID, endpoint, "", logger, nil, true, ShimOff, setup...)
}

// BrowserContext is the browser context the connection created, or "" for
// one that sees the whole browser.
func (b *Browser) BrowserContext() string { return b.browserContext }

// mine reports whether a target belongs to this connection.
func (b *Browser) mine(t targetInfo) bool {
	return b.browserContext == "" || t.BrowserContext == b.browserContext
}

func connectIn(ctx context.Context, sessionID, endpoint, token string, logger *slog.Logger, emit func(Activity), ownContext bool, shim ShimMode, setup ...func(*Browser)) (*Browser, error) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	b := &Browser{SessionID: sessionID, logger: logger, pending: map[pendingKey]*Request{}, attached: map[string]bool{}, emit: emit, oopif: oopifFromEnv(false), shim: shim}
	for _, fn := range setup {
		fn(b)
	}
	b.ctx, b.cancel = context.WithCancel(context.Background())
	c, err := dial(ctx, endpoint, token, b.handle)
	if err != nil {
		return nil, err
	}
	b.c = c
	if ownContext {
		var bc struct {
			BrowserContextID string `json:"browserContextId"`
		}
		if err := c.call(ctx, "", "Target.createBrowserContext", map[string]any{"disposeOnDetach": true}, &bc); err != nil {
			c.close()
			return nil, fmt.Errorf("create a browser context: %w", err)
		}
		b.browserContext = bc.BrowserContextID
	}
	var targets struct {
		TargetInfos []targetInfo `json:"targetInfos"`
	}
	if err := c.call(ctx, "", "Target.getTargets", nil, &targets); err != nil {
		c.close()
		return nil, err
	}
	for _, t := range targets.TargetInfos {
		if t.Type == "page" && b.mine(t) {
			if err := b.attach(ctx, t); err != nil {
				b.logger.Debug("attach page", "err", err)
			}
		} else if b.relayTarget(t) {
			b.work.Go(func() { b.attachRelay(t) })
		}
	}
	if err := c.call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil); err != nil {
		c.close()
		return nil, err
	}
	b.mu.Lock()
	n := len(b.tabs)
	b.mu.Unlock()
	if n == 0 {
		if _, err := b.NewTab(ctx, "about:blank"); err != nil {
			c.close()
			return nil, err
		}
	}
	go func() {
		<-c.done
		b.cancel()
	}()
	return b, nil
}

// Close ends the connection and waits for its goroutines.
func (b *Browser) Close() {
	b.c.close()
	b.cancel()
	b.work.Wait()
}

// Alive reports whether the connection is still open.
func (b *Browser) Alive() bool { return b.c.alive() }

type targetInfo struct {
	TargetID string `json:"targetId"`
	Type     string `json:"type"`
	URL      string `json:"url"`
	Title    string `json:"title"`
	Opener   string `json:"openerId"`
	// CanAccessOpener is false for a page opened with noopener; nil from
	// a browser that does not say.
	CanAccessOpener *bool `json:"canAccessOpener"`
	// BrowserContext is the browser context the target is in.
	BrowserContext string `json:"browserContextId"`
	// created marks a target this client just created: its renderer may
	// still be starting, so it gets longer to answer (createdEnableTimeout).
	created bool
}

func (b *Browser) attach(ctx context.Context, t targetInfo) error {
	b.mu.Lock()
	if b.attached[t.TargetID] {
		b.mu.Unlock()
		return nil
	}
	b.attached[t.TargetID] = true
	b.mu.Unlock()
	var a struct {
		SessionID string `json:"sessionId"`
	}
	if err := b.c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": t.TargetID, "flatten": true}, &a); err != nil {
		b.mu.Lock()
		delete(b.attached, t.TargetID)
		b.mu.Unlock()
		return err
	}
	b.mu.Lock()
	b.tabSeq++
	opener := t.Opener
	if t.CanAccessOpener != nil && !*t.CanAccessOpener {
		opener = ""
	}
	tab := &Tab{ID: fmt.Sprintf("t%d", b.tabSeq), TargetID: t.TargetID, Opener: opener, session: a.SessionID, URL: t.URL, Title: t.Title, inflight: map[string]bool{}, idleSince: time.Now(), dead: make(chan struct{}), ready: make(chan struct{}), shot: new(sync.Mutex)}
	b.tabs = append(b.tabs, tab)
	b.note("tab.opened", map[string]any{"tab": tab.ID, "pageId": tab.TargetID, "url": tab.URL, "title": tab.Title})
	if b.active == nil || t.Opener != "" {
		b.activate(tab)
	}
	b.mu.Unlock()
	defer close(tab.ready)
	step := enableTimeout
	if t.created {
		step = createdEnableTimeout
	}
	if err := b.enable(ctx, tab, step); err != nil {
		// A target that does not answer (a renderer that died) is
		// skipped: the next call reloads it, which brings its renderer
		// back, then enables it again.
		b.mu.Lock()
		if tab.crashed == "" {
			tab.markCrashed("it did not answer when the browser connected")
		}
		tab.unenabled = true
		b.mu.Unlock()
		return err
	}
	return nil
}

// enableTimeout bounds each step of enabling a tab.
const enableTimeout = 5 * time.Second

// createdEnableTimeout bounds each step for a tab this client just opened,
// whose renderer process may still be starting: on a busy machine with
// little free memory (seen on Windows) that alone takes over 5 seconds.
const createdEnableTimeout = 30 * time.Second

// enable turns on the CDP domains the tools read. The six independent domain
// enable calls are pipelined in FIFO order so attaching a tab takes one
// round-trip instead of six; each wait still gets its own short deadline so a
// target that never answers costs seconds, not the caller's whole context.
func (b *Browser) enable(ctx context.Context, tab *Tab, step time.Duration) error {
	cmds := [...]struct {
		method string
		params any
	}{
		{"Page.enable", nil},
		{"Page.setLifecycleEventsEnabled", map[string]any{"enabled": true}},
		{"Runtime.enable", nil},
		// A small buffer keeps recent JSON bodies for ResponseBody (the
		// site atlas hashes their shape); larger bodies are not kept.
		{"Network.enable", map[string]any{"maxTotalBufferSize": 4 << 20, "maxResourceBufferSize": 256 << 10}},
		{"Log.enable", nil},
		// Inspector.targetCrashed tells this session when its renderer dies.
		{"Inspector.enable", nil},
	}
	pending := make([]*pendingCall, 0, len(cmds))
	for _, m := range cmds {
		p, err := b.c.start(ctx, tab.session, m.method, m.params)
		if err != nil {
			for _, q := range pending {
				q.forget()
			}
			return fmt.Errorf("%s: %w", m.method, err)
		}
		pending = append(pending, p)
	}
	for i, p := range pending {
		cctx, cancel := context.WithTimeout(ctx, step)
		err := p.wait(cctx, nil, nil)
		cancel()
		if err != nil {
			for _, q := range pending[i+1:] {
				q.forget()
			}
			return fmt.Errorf("%s: %w", p.method, err)
		}
	}
	if o, ok := b.overridesFor(); ok {
		cctx, cancel := context.WithTimeout(ctx, step)
		err := b.applyOverrides(cctx, tab, o)
		cancel()
		if err != nil {
			return fmt.Errorf("apply the session's headers and user agent: %w", err)
		}
	}
	if b.oopif {
		// Out-of-process iframes attach to this session (oopif.go). A
		// browser that refuses leaves them unread, as without frames on.
		cctx, cancel := context.WithTimeout(ctx, step)
		if err := b.c.call(cctx, tab.session, "Target.setAutoAttach", autoAttach, nil); err != nil {
			b.logger.Debug("auto-attach iframes", "err", err)
		}
		cancel()
	}
	// WebMCP is best effort: a browser without the domain still works.
	b.enableWebMCP(ctx, tab, step)
	b.mu.Lock()
	tab.unenabled = false
	b.mu.Unlock()
	return nil
}

func (b *Browser) tabBySession(session string) *Tab {
	for _, t := range b.tabs {
		if t.session == session {
			return t
		}
	}
	return nil
}

func (b *Browser) removeTab(target string) {
	for i, t := range b.tabs {
		if t.TargetID == target {
			b.tabs = append(b.tabs[:i], b.tabs[i+1:]...)
			delete(b.attached, target)
			b.note("tab.closed", map[string]any{"tab": t.ID, "pageId": t.TargetID})
			if b.active == t {
				b.active = nil
				if len(b.tabs) > 0 {
					b.activate(b.tabs[len(b.tabs)-1])
				}
			}
			return
		}
	}
}

func (b *Browser) addLog(e LogEntry) {
	b.seq++
	e.Seq = b.seq
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	if len(e.Text) > 2000 {
		e.Text = e.Text[:2000] + "…"
	}
	if len(b.logs) < maxLogs {
		b.logs = append(b.logs, e)
		return
	}
	b.logs[b.logHead] = e
	b.logHead = (b.logHead + 1) % maxLogs
}

// handle runs on the connection's reader goroutine.
func (b *Browser) handle(e event) {
	switch e.method {
	case "Runtime.bindingCalled":
		if b.relayEvent(e) {
			return
		}
	case "Target.targetCreated":
		var p struct{ TargetInfo targetInfo }
		if json.Unmarshal(e.params, &p) == nil && b.relayTarget(p.TargetInfo) {
			t := p.TargetInfo
			b.work.Go(func() { b.attachRelay(t) })
			return
		}
		if json.Unmarshal(e.params, &p) == nil && p.TargetInfo.Type == "page" && b.mine(p.TargetInfo) {
			b.mu.Lock()
			known := b.attached[p.TargetInfo.TargetID]
			b.mu.Unlock()
			if !known {
				// The target was just created (a popup, a new tab, the
				// throwaway tab of check_page), often by this client, which
				// then finds it already attached here. Its renderer may
				// still be starting, so it gets the deadline of a created
				// target: with enableTimeout a busy machine had new tabs
				// marked crashed before their renderer first answered.
				t := p.TargetInfo
				t.created = true
				b.work.Go(func() {
					ctx, cancel := context.WithTimeout(b.ctx, createdEnableTimeout+10*time.Second)
					defer cancel()
					_ = b.attach(ctx, t)
				})
			}
		}
		return
	case "Target.targetDestroyed":
		var p struct{ TargetID string }
		if json.Unmarshal(e.params, &p) == nil {
			b.relayGone(p.TargetID)
			b.mu.Lock()
			b.removeTab(p.TargetID)
			b.mu.Unlock()
		}
		return
	case "Target.attachedToTarget":
		b.frameAttached(e)
		return
	case "Target.detachedFromTarget":
		b.frameDetached(e.params)
		var p struct{ TargetID string }
		if json.Unmarshal(e.params, &p) == nil {
			b.relayGone(p.TargetID)
			b.mu.Lock()
			b.removeTab(p.TargetID)
			b.mu.Unlock()
		}
		return
	case "Target.targetCrashed":
		var p struct {
			TargetID  string `json:"targetId"`
			Status    string `json:"status"`
			ErrorCode int    `json:"errorCode"`
		}
		if json.Unmarshal(e.params, &p) == nil {
			b.mu.Lock()
			for _, t := range b.tabs {
				if t.TargetID == p.TargetID {
					t.crashEvent(crashTarget, crashReason(p.Status, p.ErrorCode))
				}
				if t.oop != nil {
					if f := t.oop.byFrameID(p.TargetID); f != nil {
						frameCrashed(t, f)
					}
				}
			}
			b.mu.Unlock()
		}
		return
	case "Target.targetInfoChanged":
		var p struct{ TargetInfo targetInfo }
		if json.Unmarshal(e.params, &p) == nil {
			b.mu.Lock()
			for _, t := range b.tabs {
				if t.TargetID == p.TargetInfo.TargetID {
					if t.URL != p.TargetInfo.URL || t.Title != p.TargetInfo.Title {
						nav := map[string]any{"tab": t.ID, "pageId": t.TargetID, "url": p.TargetInfo.URL, "title": p.TargetInfo.Title}
						if t.doc != nil && t.doc.Status > 0 && t.doc.URL == p.TargetInfo.URL {
							nav["status"] = t.doc.Status
						}
						b.note("navigation", nav)
					}
					t.URL, t.Title = p.TargetInfo.URL, p.TargetInfo.Title
				}
			}
			b.mu.Unlock()
		}
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	tab := b.tabBySession(e.session)
	if tab == nil {
		if b.oopif {
			b.frameEvent(e)
		}
		return
	}
	if h := tab.hooks[e.method]; h != nil {
		h(e.params)
	}
	switch {
	case strings.HasPrefix(e.method, "Network."):
		b.network(tab, e.method, e.params)
	case strings.HasPrefix(e.method, "WebMCP."):
		b.webmcpEvent(tab, e.method, e.params)
	case e.method == "Page.screencastFrame":
		var p struct {
			Data      []byte    `json:"data"`
			SessionID int       `json:"sessionId"`
			Metadata  frameMeta `json:"metadata"`
		}
		if json.Unmarshal(e.params, &p) == nil {
			b.c.send(tab.session, "Page.screencastFrameAck", map[string]any{"sessionId": p.SessionID})
			if tab.frames != nil {
				tab.frames.add(p.Data, p.Metadata, false)
			}
			if tab.live != nil {
				tab.live(p.Data, FrameInfo{DeviceWidth: p.Metadata.DeviceWidth, DeviceHeight: p.Metadata.DeviceHeight}) // under b.mu: it only keeps the frame
			}
		}
	case e.method == "Page.frameStartedLoading" || e.method == "Page.frameRequestedNavigation":
		var p struct {
			FrameID string `json:"frameId"`
		}
		if json.Unmarshal(e.params, &p) == nil && p.FrameID == tab.TargetID {
			tab.navs++
			tab.loading = true
		}
	case e.method == "Page.frameStoppedLoading":
		var p struct {
			FrameID string `json:"frameId"`
		}
		if json.Unmarshal(e.params, &p) == nil && p.FrameID == tab.TargetID {
			tab.loading = false
		}
	case e.method == "Page.frameNavigated":
		var p struct {
			Frame struct {
				ID, ParentID, URL string
			}
		}
		if json.Unmarshal(e.params, &p) == nil {
			tab.webmcpNavigated(p.Frame.ID)
		}
		if json.Unmarshal(e.params, &p) == nil && p.Frame.ParentID == "" {
			tab.URL = p.Frame.URL
			tab.docs++
			// A new document: the refs of the old one no longer apply.
			if len(tab.refs) > 0 {
				if tab.old == nil || len(tab.old) > maxRefs {
					tab.old = make(map[int64]bool, len(tab.refs))
				}
				for k := range tab.refs {
					tab.old[k] = true
				}
				tab.refs = nil
			}
		}
	case e.method == "Page.loadEventFired":
		if tab.loaded != nil {
			close(tab.loaded)
			tab.loaded = nil
		}
	case e.method == "Page.javascriptDialogOpening":
		var p struct {
			Type, Message, DefaultPrompt string
		}
		if json.Unmarshal(e.params, &p) == nil && !b.autoAnswer(tab, p.Type, p.Message, p.DefaultPrompt) {
			tab.dialog = &Dialog{p.Type, p.Message, p.DefaultPrompt}
			if tab.opened != nil {
				close(tab.opened)
				tab.opened = nil
			}
			b.note("dialog.opened", map[string]any{"tab": tab.ID, "pageId": tab.TargetID, "kind": p.Type, "message": clipText(p.Message, 500)})
			b.addLog(LogEntry{Tab: tab.ID, Level: "info", Source: "dialog", Text: p.Type + " dialog: " + p.Message})
		}
	case e.method == "Inspector.targetCrashed":
		tab.crashEvent(crashInspector, "crashed")
	case e.method == "Page.javascriptDialogClosed":
		var p struct {
			Result bool `json:"result"`
		}
		_ = json.Unmarshal(e.params, &p)
		if tab.dialog != nil {
			b.note("dialog.closed", map[string]any{"tab": tab.ID, "pageId": tab.TargetID, "accepted": p.Result})
		}
		tab.dialog = nil
	case e.method == "Runtime.consoleAPICalled":
		var p struct {
			Type       string
			Args       []remoteObject
			StackTrace *struct {
				CallFrames []struct {
					URL        string
					LineNumber int
				}
			}
		}
		if json.Unmarshal(e.params, &p) == nil {
			parts := make([]string, 0, len(p.Args))
			for _, a := range p.Args {
				parts = append(parts, a.text())
			}
			entry := LogEntry{Tab: tab.ID, Level: consoleLevel(p.Type), Text: strings.Join(parts, " "), Source: "console"}
			if p.StackTrace != nil && len(p.StackTrace.CallFrames) > 0 {
				entry.URL, entry.Line = p.StackTrace.CallFrames[0].URL, p.StackTrace.CallFrames[0].LineNumber+1
			}
			b.addLog(entry)
		}
	case e.method == "Runtime.exceptionThrown":
		var p struct {
			ExceptionDetails struct {
				Text       string
				URL        string
				LineNumber int
				Exception  *remoteObject
			}
		}
		if json.Unmarshal(e.params, &p) == nil {
			d := p.ExceptionDetails
			text := d.Text
			if d.Exception != nil && d.Exception.Description != "" {
				text = d.Exception.Description
			}
			b.addLog(LogEntry{Tab: tab.ID, Level: "exception", Text: text, URL: d.URL, Line: d.LineNumber + 1, Source: "exception"})
		}
	case e.method == "Log.entryAdded":
		var p struct {
			Entry struct {
				Source, Level, Text, URL string
				LineNumber               int
			}
		}
		if json.Unmarshal(e.params, &p) == nil {
			// Chromium also reports failed requests here; the network log
			// already has them, but keeping the line matches DevTools.
			b.addLog(LogEntry{Tab: tab.ID, Level: logLevel(p.Entry.Level), Text: p.Entry.Text, URL: p.Entry.URL, Line: p.Entry.LineNumber, Source: p.Entry.Source})
		}
	}
}

func consoleLevel(t string) string {
	switch t {
	case "error", "assert":
		return "error"
	case "warning":
		return "warning"
	case "debug":
		return "debug"
	case "info":
		return "info"
	default:
		return "log"
	}
}

func logLevel(l string) string {
	switch l {
	case "error":
		return "error"
	case "warning":
		return "warning"
	case "verbose":
		return "debug"
	default:
		return "info"
	}
}

type remoteObject struct {
	Type        string          `json:"type"`
	Subtype     string          `json:"subtype"`
	Value       json.RawMessage `json:"value"`
	Description string          `json:"description"`
	ObjectID    string          `json:"objectId"`
}

func (o remoteObject) text() string {
	if len(o.Value) > 0 {
		var s string
		if json.Unmarshal(o.Value, &s) == nil {
			return s
		}
		return string(o.Value)
	}
	if o.Description != "" {
		return o.Description
	}
	return o.Type
}

// Tabs lists the open tabs, the active one marked.
func (b *Browser) Tabs() (list []Tab, active string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, t := range b.tabs {
		list = append(list, Tab{ID: t.ID, TargetID: t.TargetID, Opener: t.Opener, URL: t.URL, Title: t.Title})
	}
	if b.active != nil {
		active = b.active.ID
	}
	return list, active
}

// RefreshTabs updates the tabs' titles and URLs from the browser, since
// target events can lag behind a load or not come at all for a title set by
// script.
func (b *Browser) RefreshTabs(ctx context.Context) {
	var r struct {
		TargetInfos []targetInfo `json:"targetInfos"`
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if b.c.call(ctx, "", "Target.getTargets", nil, &r) != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, info := range r.TargetInfos {
		for _, t := range b.tabs {
			if t.TargetID == info.TargetID {
				t.URL, t.Title = info.URL, info.Title
			}
		}
	}
}

// ErrNoTab means the tab ID is unknown.
var ErrNoTab = errors.New("no such tab")

// TargetOf returns the page target id of a tab (t1, t2... or a target id;
// "" for the active tab).
func (b *Browser) TargetOf(id string) (string, error) {
	t, err := b.tab(id)
	if err != nil {
		return "", err
	}
	return t.TargetID, nil
}

// tab returns the tab with id, or the active tab when id is empty.
func (b *Browser) tab(id string) (*Tab, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if id == "" {
		if b.active == nil {
			return nil, errors.New("the browser has no open tab; open one with tabs action=open")
		}
		return b.active, nil
	}
	for _, t := range b.tabs {
		if t.ID == id || t.TargetID == id {
			return t, nil
		}
	}
	return nil, fmt.Errorf("%w %q; list tabs with the tabs tool", ErrNoTab, id)
}

// NewTab opens a tab, makes it active and returns its ID.
func (b *Browser) NewTab(ctx context.Context, url string) (string, error) {
	if url == "" {
		url = "about:blank"
	}
	var r struct {
		TargetID string `json:"targetId"`
	}
	params := map[string]any{"url": url}
	if b.browserContext != "" {
		params["browserContextId"] = b.browserContext
	}
	if err := b.c.call(ctx, "", "Target.createTarget", params, &r); err != nil {
		return "", err
	}
	if err := b.attach(ctx, targetInfo{TargetID: r.TargetID, Type: "page", URL: url, created: true}); err != nil {
		return "", err
	}
	// Target discovery may be attaching the same target at this moment, in
	// which case attach returned at once and the tab appears shortly.
	for wait := time.Now().Add(3 * time.Second); ; {
		b.mu.Lock()
		for _, t := range b.tabs {
			if t.TargetID == r.TargetID {
				b.activate(t)
				b.mu.Unlock()
				// Discovery may still be enabling the tab: a navigation
				// before Network.enable lands would go unrecorded.
				if t.ready != nil {
					select {
					case <-t.ready:
					case <-ctx.Done():
						return "", ctx.Err()
					}
				}
				return t.ID, nil
			}
		}
		b.mu.Unlock()
		if time.Now().After(wait) || ctx.Err() != nil {
			return "", errors.New("the new tab closed before it could be used")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// SwitchTab makes a tab active and brings it to the front.
func (b *Browser) SwitchTab(ctx context.Context, id string) error {
	t, err := b.tab(id)
	if err != nil {
		return err
	}
	if err := b.c.call(ctx, "", "Target.activateTarget", map[string]any{"targetId": t.TargetID}, nil); err != nil {
		return err
	}
	b.mu.Lock()
	b.activate(t)
	b.mu.Unlock()
	return nil
}

// CloseTab closes a tab.
func (b *Browser) CloseTab(ctx context.Context, id string) error {
	t, err := b.tab(id)
	if err != nil {
		return err
	}
	if err := b.c.call(ctx, "", "Target.closeTarget", map[string]any{"targetId": t.TargetID}, nil); err != nil {
		return err
	}
	b.mu.Lock()
	b.removeTab(t.TargetID)
	b.mu.Unlock()
	return nil
}

// Logs returns entries after seq, optionally only those at or above a level,
// and the cursor to pass as after next time. The cursor is read with the
// list, so nothing logged in between is skipped.
func (b *Browser) Logs(after int64, levels map[string]bool, limit int) ([]LogEntry, int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []LogEntry
	visit := func(entries []LogEntry) {
		for _, e := range entries {
			if e.Seq > after && (levels == nil || levels[e.Level]) {
				out = append(out, e)
			}
		}
	}
	visit(b.logs[b.logHead:])
	visit(b.logs[:b.logHead])
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, b.seq
}

// Mark returns the latest log and request sequence numbers, so a caller can
// ask for what happened after it.
func (b *Browser) Mark() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seq
}

// call runs a command in a tab's session. A tab whose renderer has died gets
// nothing sent: Chromium would never answer. A call already waiting when the
// renderer dies stops waiting; its write has finished by then, so the
// browser's connection stays open.
//
// A JavaScript dialog blocks the page, and with it most commands, until it
// is answered. A command that a dialog opened during (or that runs past
// dialogGrace while one is open) returns a DialogError instead of waiting.
func (b *Browser) call(ctx context.Context, t *Tab, method string, params, out any) error {
	session, params, f, err := b.route(t, params)
	if err != nil {
		return err
	}
	if f == nil {
		return b.callSession(ctx, t, session, method, params, out)
	}
	// A command on an out-of-process frame's element (oopif.go).
	var raw json.RawMessage
	if err := b.callSession(ctx, t, session, method, params, &raw); err != nil {
		return err
	}
	if raw, err = b.fromFrame(ctx, t, f, method, raw); err != nil {
		return err
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// callSession is call on one of the tab's sessions: its own, or one of its
// out-of-process frames'.
func (b *Browser) callSession(ctx context.Context, t *Tab, session, method string, params, out any) error {
	answer := method == "Page.handleJavaScriptDialog"
	b.mu.Lock()
	dead := t.dead
	gone, live := frameSignal(t, session)
	open := t.dialog != nil
	var opened chan struct{}
	if !answer {
		if t.opened == nil {
			t.opened = make(chan struct{})
		}
		opened = t.opened
	}
	b.mu.Unlock()
	if dead != nil {
		select {
		case <-dead:
			return fmt.Errorf("%w: the page in tab %s crashed; the next call reloads it", ErrCrashed, t.ID)
		default:
		}
	}
	if !live {
		return fmt.Errorf("%s: %w", method, ErrFrameLost)
	}
	abort := dead
	if gone != nil {
		// A call on a frame's session also ends when the frame goes.
		both := make(chan struct{})
		stop := make(chan struct{})
		defer close(stop)
		go func() {
			select {
			case <-dead:
			case <-gone:
			case <-stop:
				return
			}
			close(both)
		}()
		abort = both
	}
	var wait <-chan time.Time
	if open && !answer {
		timer := time.NewTimer(dialogGrace)
		defer timer.Stop()
		wait, opened = timer.C, nil
	}
	cctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if opened != nil || wait != nil {
		done := make(chan struct{})
		defer close(done)
		go func() {
			select {
			case <-opened:
				cancel(errDialog)
			case <-wait:
				cancel(errDialog)
			case <-done:
			}
		}()
	}
	err := b.c.callAbort(cctx, abort, session, method, params, out)
	if errors.Is(err, errAborted) && gone != nil {
		select {
		case <-gone:
			return fmt.Errorf("%s: %w", method, ErrFrameLost)
		default:
		}
	}
	if errors.Is(err, errAborted) {
		return fmt.Errorf("%w: the page in tab %s crashed during this call; the next call reloads it", ErrCrashed, t.ID)
	}
	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(cctx), errDialog) {
		b.mu.Lock()
		d := t.dialog
		b.mu.Unlock()
		if d != nil {
			return &DialogError{*d}
		}
	}
	return err
}

// ErrCrashed is a call that ended because the tab's renderer died.
var ErrCrashed = errors.New("page crashed")

// clipText shortens s to at most n bytes on a rune boundary.
func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
