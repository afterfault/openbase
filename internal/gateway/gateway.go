// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package gateway authenticates CDP connections and bridges them to session agents.
package gateway

import (
	"cmp"
	"context"
	"crypto/rand"

	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/navpolicy"
	"github.com/afterfault/openbase/internal/telemetry"
	"github.com/coder/websocket"
)

// Options configures a Gateway.
type Options struct {
	Directory contract.SessionDirectory
	Observer  contract.ConnectionObserver
	Logs      contract.LogSink
	Logger    *slog.Logger
	// IdleTimeout limits inactivity in either direction. Zero selects ten minutes.
	IdleTimeout time.Duration
	// HumanControl reports whether a person holds control of a session;
	// while one does, commands that act on the page are refused with a
	// human_in_control error. Nil: never.
	HumanControl func(ctx context.Context, session string) (bool, error)
	// TabOwners lists a session's owned tabs by page target id
	// (docs/tab-ownership.md). While any tab is owned, a command that acts on
	// a tab another principal owns is refused with tab_owned_by_other, and
	// every command to another principal's private tab with tab_private. A
	// connection's principal is the client name it sends in ClientParam or
	// ClientHeader. Nil, or a session with no owned tabs: no checks.
	TabOwners func(ctx context.Context, session string) (map[string]TabOwner, error)
}

// Gateway implements contract.Gateway.
type Gateway struct {
	opts     Options
	mu       sync.Mutex
	sessions map[string]map[*connection]bool // false during the upstream handshake
	releases uint64
	logs     logQueue
	// cookies holds each session's cookie values seen by its CDP log, so a
	// value written on one connection is redacted on the others too.
	cookies map[string]*cookieValues
	// pauses holds idle sleep's state of the sessions it has paused.
	pauses map[string]*pauseState
}

var (
	_ contract.Gateway    = (*Gateway)(nil)
	_ contract.PauseAware = (*Gateway)(nil)
)

// pauseState: paused while idle sleep has frozen the session's sandbox; gen
// counts pauses, so a ping that failed across a pause is recognised.
type pauseState struct {
	paused   atomic.Bool
	gen      atomic.Uint64
	lastWake atomic.Int64
	// lastClient is when this replica last relayed a client message to the
	// session (UnixNano).
	lastClient atomic.Int64
}

// pauseSkew allows for clock skew between this replica and the session's
// owner when a pause is compared with lastClient. It is far below the
// shortest idleTimeoutSec (10 s), so the message the session went quiet
// after never wakes it.
const pauseSkew = time.Second

func (g *Gateway) pauseOf(id string) *pauseState {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.pauses[id]
	if p == nil {
		p = &pauseState{}
		g.pauses[id] = p
	}
	return p
}

// SetPaused implements contract.PauseAware.
func (g *Gateway) SetPaused(id string, paused bool, since time.Time) {
	p := g.pauseOf(id)
	if paused {
		p.gen.Add(1)
	}
	p.paused.Store(paused)
	// A message relayed here after the owner decided to pause may still be
	// on its way to the agent, which then freezes without seeing it. Paired
	// with clientMessage (it records, then reads paused; this stores paused,
	// then reads the record), one of the two always wakes the session.
	if paused && !since.IsZero() && p.lastClient.Load() > since.Add(-pauseSkew).UnixNano() {
		g.wake(id, p)
	}
}

// clientMessage records a client message relayed to the session and wakes
// the session if it is paused.
func (g *Gateway) clientMessage(id string, p *pauseState) {
	p.lastClient.Store(time.Now().UnixNano())
	if p.paused.Load() {
		g.wake(id, p)
	}
}

// wake asks the control plane to resume a paused session, at most every
// 250 ms per session.
func (g *Gateway) wake(id string, p *pauseState) {
	w, ok := g.opts.Observer.(contract.SessionWaker)
	if !ok {
		return
	}
	now := time.Now().UnixNano()
	last := p.lastWake.Load()
	if now-last < int64(250*time.Millisecond) || !p.lastWake.CompareAndSwap(last, now) {
		return
	}
	w.WakeSession(id)
}

type connection struct {
	started    time.Time
	activity   atomic.Int64
	stopOnce   sync.Once
	done       chan struct{}
	reason     contract.DisconnectReason
	cancelDial context.CancelFunc
}

func (c *connection) touch() { c.activity.Store(int64(time.Since(c.started))) }

func (c *connection) onPing(context.Context, []byte) bool { c.touch(); return true }

func (c *connection) stop(reason contract.DisconnectReason) {
	c.stopOnce.Do(func() {
		c.reason = reason
		close(c.done)
		c.cancelDial()
	})
}

// New returns a gateway. Workers run only while there is traffic or queued work.
func New(opts Options) *Gateway {
	if opts.IdleTimeout <= 0 {
		opts.IdleTimeout = 10 * time.Minute
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Gateway{opts: opts, sessions: make(map[string]map[*connection]bool), pauses: make(map[string]*pauseState), logs: logQueue{sink: opts.Logs}}
}

func route(path string) (string, bool) {
	switch path {
	case "/", "/connect", "/devtools/browser":
		return contract.AgentPathBrowserCDP, true
	}
	if id, ok := strings.CutPrefix(path, "/devtools/browser/"); ok && wsrelay.TargetID(id) {
		return contract.AgentPathBrowserCDP, true
	}
	if id, ok := strings.CutPrefix(path, "/devtools/page/"); ok && wsrelay.TargetID(id) {
		return contract.AgentPathPageCDP + id, true
	}
	return "", false
}

func (g *Gateway) resolve(r *http.Request) (contract.SessionTarget, error) {
	q := r.URL.Query()
	if g.opts.Directory == nil {
		return contract.SessionTarget{}, errors.New("session directory unavailable")
	}
	if q.Has("signingKey") {
		if key := q.Get("signingKey"); key != "" {
			return g.opts.Directory.ResolveSigningKey(r.Context(), key)
		}
	} else {
		key := q.Get("apiKey")
		if key == "" {
			key = r.Header.Get("X-BB-API-Key")
		}
		if key != "" && q.Get("sessionId") != "" {
			return g.opts.Directory.ResolveAPIKey(r.Context(), key, q.Get("sessionId"))
		}
	}
	return contract.SessionTarget{}, contract.ErrUnauthorized
}

func directoryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, contract.ErrUnauthorized):
		wsrelay.HTTPError(w, 401, "Invalid connection credentials")
	case errors.Is(err, contract.ErrNotFound):
		wsrelay.HTTPError(w, 404, "Session not found")
	case errors.Is(err, contract.ErrNotRunning):
		wsrelay.HTTPError(w, 410, "Session is no longer running")
	default:
		wsrelay.HTTPError(w, 502, "Session directory unavailable")
	}
}

// reserve registers pending dials too. If release raced credential resolution,
// read the directory again so a stale target cannot slip through CloseSession.
func (g *Gateway) reserve(r *http.Request, c *connection) (contract.SessionTarget, error) {
	g.mu.Lock()
	epoch := g.releases
	g.mu.Unlock()
	target, err := g.resolve(r)
	if err != nil {
		return target, err
	}
	g.mu.Lock()
	if g.sessions[target.SessionID] == nil {
		g.sessions[target.SessionID] = make(map[*connection]bool)
	}
	g.sessions[target.SessionID][c] = false
	recheck := epoch != g.releases
	g.mu.Unlock()
	if recheck {
		fresh, err := g.resolve(r)
		if err == nil && fresh.SessionID == target.SessionID {
			return fresh, nil
		}
		g.remove(target.SessionID, c)
		if err == nil {
			err = contract.ErrUnauthorized
		}
		return contract.SessionTarget{}, err
	}
	return target, nil
}

func (g *Gateway) remove(id string, c *connection) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.sessions[id], c)
	if len(g.sessions[id]) == 0 {
		delete(g.sessions, id)
		delete(g.cookies, id)
	}
}

func (g *Gateway) sessionCookies(id string) *cookieValues {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cookies == nil {
		g.cookies = make(map[string]*cookieValues)
	}
	v := g.cookies[id]
	if v == nil {
		v = &cookieValues{}
		g.cookies[id] = v
	}
	return v
}

// ServeHTTP authenticates each WebSocket upgrade before contacting the session.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w, r, trace := telemetry.StartConnect(w, r)
	defer trace.End()
	path, ok := route(r.URL.EscapedPath())
	if !ok {
		wsrelay.HTTPError(w, 404, "Unknown CDP endpoint")
		return
	}
	if !wsrelay.Upgrade(r) {
		wsrelay.HTTPError(w, 400, "A WebSocket upgrade is required")
		return
	}
	dialCtx, cancel := context.WithCancel(r.Context())
	defer cancel()
	c := &connection{started: time.Now(), done: make(chan struct{}), cancelDial: cancel}
	target, err := g.reserve(r.WithContext(dialCtx), c)
	if err != nil {
		select {
		case <-c.done:
			directoryError(w, contract.ErrNotRunning)
		default:
			directoryError(w, err)
		}
		return
	}
	trace.Session(target.SessionID)
	pause := g.pauseOf(target.SessionID)
	if target.Paused || pause.paused.Load() {
		// The agent answers the dial once the sandbox is thawed.
		g.wake(target.SessionID, pause)
	}
	var id string
	defer func() {
		g.remove(target.SessionID, c)
		// The observer may query the count or synchronously release this session.
		if id != "" && g.opts.Observer != nil {
			g.opts.Observer.ClientDisconnected(target.SessionID, id, c.reason)
		}
	}()
	endpoint, err := url.Parse(target.AgentURL)
	if err != nil || endpoint.Host == "" || endpoint.User != nil || target.AgentToken == "" ||
		(endpoint.Scheme != "http" && endpoint.Scheme != "https") {
		wsrelay.HTTPError(w, 502, "Invalid session agent endpoint")
		return
	}
	// Commands that would get around the session's navigation policy are
	// refused here, before they reach the session (the agent checks again
	// for clients that connect from inside the session).
	nav, err := navpolicy.NewCDPFilter(target.Navigation)
	if err != nil {
		wsrelay.HTTPError(w, 502, "Invalid session navigation policy")
		return
	}
	gate := NewControlGate(target.SessionID, g.opts.HumanControl)
	page, _ := strings.CutPrefix(path, contract.AgentPathPageCDP)
	if page == path {
		page = ""
	}
	owners := newOwnerGate(target.SessionID, Principal(cmp.Or(r.URL.Query().Get(ClientParam), r.Header.Get(ClientHeader))), page, g.opts.TabOwners).
		withLinks(func(ctx context.Context) (map[string]string, error) {
			return PageOpeners(ctx, target.AgentURL, target.AgentToken)
		})
	ctx := r.Context()
	filter := func(msg []byte) ([]byte, []byte) {
		if reply := gate.Refuse(ctx, msg); reply != nil {
			return nil, reply
		}
		if reply := owners.refuse(ctx, msg); reply != nil {
			return nil, reply
		}
		forward, reply, _ := nav.Message(msg)
		return forward, reply
	}
	endpoint.Scheme = "ws" + strings.TrimPrefix(endpoint.Scheme, "http")
	endpoint.Path, endpoint.RawPath, endpoint.RawQuery, endpoint.Fragment = strings.TrimRight(endpoint.Path, "/")+path, "", "", ""
	up, err := wsrelay.Dial(dialCtx, endpoint.String(), target.AgentToken, c.onPing)
	if err != nil {
		select {
		case <-c.done:
			directoryError(w, contract.ErrNotRunning)
		default:
			g.opts.Logger.Warn("session agent did not accept the connection", "session_id", target.SessionID, "error", err.Error())
			wsrelay.HTTPError(w, 502, "Session agent unavailable")
		}
		return
	}
	defer up.CloseNow() //nolint:errcheck // teardown
	// Web clients on other origins can use an explicit connect URL. The gateway
	// never authenticates using ambient cookies or browser credentials.
	client, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, OnPingReceived: c.onPing})
	if err != nil {
		return
	}
	defer client.CloseNow() //nolint:errcheck // teardown
	trace.Connected()
	client.SetReadLimit(wsrelay.ReadLimit)
	g.mu.Lock()
	g.sessions[target.SessionID][c] = true
	g.mu.Unlock()
	id = rand.Text()
	if g.opts.Observer != nil {
		g.opts.Observer.ClientConnected(target.SessionID, id)
	}
	g.bridge(r.Context(), c, pause, target.SessionID, path, client, up, []string{target.AgentToken, r.URL.Query().Get("signingKey"), r.URL.Query().Get("apiKey"), r.Header.Get("X-BB-API-Key")}, filter, nav.Oversize, owners.tap())
}

// CloseSession also cancels handshakes still contacting the agent.
func (g *Gateway) CloseSession(id string, reason contract.DisconnectReason) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.releases++
	for c := range g.sessions[id] {
		c.stop(reason)
	}
	if reason == contract.DisconnectSessionEnded {
		delete(g.pauses, id)
	}
}

// ActiveConnections counts upgraded clients of this session.
func (g *Gateway) ActiveConnections(id string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, active := range g.sessions[id] {
		if active {
			n++
		}
	}
	return n
}

// DroppedLogs counts log records discarded by bounded capture or storage queues.
func (g *Gateway) DroppedLogs() uint64 { return g.logs.dropped.Load() }
