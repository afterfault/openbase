// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package tunnel carries a developer machine's localhost into running browser
// sessions, for coding agents that test their dev server in a cloud browser.
//
// The developer runs the CLI (Run), which holds a control WebSocket to the
// control plane authenticated with the project's API key. The Registry keeps
// the open tunnels per project and attaches a tunnel to a running session by
// asking that session's agent to listen on the tunnel's port on loopback inside
// the container. When Chromium connects there, the agent opens a WebSocket to
// the Registry's internal listener; the Registry tells the CLI to open a data
// WebSocket for that stream, the CLI dials the developer's local port, and the
// Registry relays bytes between the two WebSockets. Each browser TCP connection
// is one pair of WebSockets, so WebSocket flow control is TCP flow control and
// raw bytes (HTTP, HMR WebSockets, anything else) pass unchanged.
//
// The registry is in memory: tunnels, attachments and pending streams live in
// one control-plane process, so tunnels work with a single control-plane
// replica. After a control-plane restart the CLI reconnects on its own and gets
// a new tunnel id; a tunnel bound to a session with --session re-attaches.
package tunnel

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/coder/websocket"
	"github.com/google/uuid"
)

// Limits.
const (
	// pairTimeout bounds how long a browser connection waits for the CLI to
	// open its data stream.
	pairTimeout = 10 * time.Second
	// maxStreams caps concurrent browser connections per tunnel.
	maxStreams = 256
	// maxTunnels caps open tunnels per project.
	maxTunnels = 64
	// pingInterval and pingTimeout keep idle control channels alive through
	// proxies and detect CLIs that vanished without closing.
	pingInterval = 10 * time.Second
	pingTimeout  = 10 * time.Second
	writeTimeout = 10 * time.Second
	agentTimeout = 10 * time.Second
	// dataReadLimit applies to one data message; peers write at most 32 KiB.
	dataReadLimit = 1 << 20
	maxNameLen    = 128
)

// closedByAPI is the control-channel close code after DELETE: the CLI stops
// instead of reconnecting.
const closedByAPI websocket.StatusCode = 4000

// ErrPortUnavailable means the session cannot listen on the tunnel's port:
// something inside the container already uses it, or it is below 1024 or one of
// the agent's own ports.
var ErrPortUnavailable = errors.New("the session cannot listen on this port")

var (
	errClosed     = errors.New("tunnel registry is closed")
	errTooMany    = errors.New("too many open tunnels for this project")
	errStreamsCap = errors.New("too many concurrent connections through this tunnel")
	errAgent      = errors.New("session agent rejected the tunnel")
)

// ErrNotOwner refuses attaching a tunnel another API key opened without
// --share.
var ErrNotOwner = errors.New("this tunnel was opened by another API key; open it with --share to let other keys attach it")

// Info describes one open tunnel.
type Info struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`                // CLI --name, default "localhost:<port>"
	Port      int       `json:"port"`                // developer port, also the loopback port inside sessions
	SessionID string    `json:"sessionId,omitempty"` // set when the CLI bound it to one session
	CreatedAt time.Time `json:"createdAt"`
	Attached  []string  `json:"attachedSessions"`
	// Shared tunnels can be attached by any key of the project; others only
	// by the key that opened them. Attachable says whether the caller may.
	Shared     bool `json:"shared"`
	Attachable bool `json:"attachable"`
}

// Sessions is the control plane's view of sessions the registry needs.
type Sessions interface {
	// Agent resolves a RUNNING session of the project to its agent base URL (http://ip:9223) and bearer token.
	// Errors: contract.ErrNotFound (unknown session or other project), contract.ErrNotRunning.
	Agent(ctx context.Context, projectID, sessionID string) (agentURL, agentToken string, err error)
	// AgentProject authenticates an agent bearer token for sessionID (internal listener) and returns the session's project.
	AgentProject(ctx context.Context, sessionID, token string) (projectID string, err error)
}

// Options configure a Registry.
type Options struct {
	Sessions Sessions
	// Authenticate does API-key auth for public routes and returns the
	// project and a stable ID of the key (never the key itself); it returns
	// contract.ErrUnauthorized.
	Authenticate func(r *http.Request) (projectID, keyID string, err error)
	Logger       *slog.Logger
}

// Registry holds the open tunnels of every project in memory.
type Registry struct {
	sessions     Sessions
	authenticate func(*http.Request) (string, string, error)
	log          *slog.Logger
	agents       *http.Client

	// Tunable in tests.
	pairTimeout  time.Duration
	pingInterval time.Duration
	pingTimeout  time.Duration
	maxStreams   int

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup // control readers, pingers and detach calls

	mu      sync.Mutex
	closed  bool
	tunnels map[string]*tunnel
}

// tunnel is one CLI's control channel and its streams. Fields after ctrl are
// guarded by Registry.mu.
type tunnel struct {
	id, project, name, sessionID string
	key                          string // ID of the API key that opened it
	shared                       bool   // any key of the project may attach it
	port                         int
	created                      time.Time
	ctx                          context.Context
	cancel                       context.CancelFunc
	ctrl                         *websocket.Conn

	attached []string
	streams  map[uint64]*stream // waiting for the CLI's data WebSocket
	active   int                // waiting plus relaying
	next     uint64
}

// stream is one browser connection waiting for its data WebSocket. Exactly one
// party sends on conn: whoever removes the stream from tunnel.streams. The
// agent-side handler closes done when it stops using the pair.
type stream struct {
	id   uint64
	hash [sha256.Size]byte
	conn chan *websocket.Conn // nil: the CLI could not reach the local port
	done chan struct{}
}

// control is one message on the control channel. Server to CLI: ready, open,
// attached, detached, attachFailed. CLI to server: refused.
type control struct {
	Type      string `json:"type"`
	TunnelID  string `json:"tunnelId,omitempty"`
	Name      string `json:"name,omitempty"`
	Port      int    `json:"port,omitempty"`
	Stream    uint64 `json:"stream,omitempty"`
	Token     string `json:"token,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	Message   string `json:"message,omitempty"`
}

// NewRegistry returns an empty registry. Close it to end every tunnel.
func NewRegistry(opts Options) *Registry {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Registry{sessions: opts.Sessions, authenticate: opts.Authenticate, log: log, agents: wsrelay.PrivateHTTP,
		pairTimeout: pairTimeout, pingInterval: pingInterval, pingTimeout: pingTimeout, maxStreams: maxStreams,
		ctx: ctx, cancel: cancel, tunnels: map[string]*tunnel{}}
}

// Close ends every tunnel and waits for the goroutines the registry owns.
// Handlers still running return promptly because their contexts end.
func (r *Registry) Close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.cancel()
	r.wg.Wait()
}

// Public serves the API-key routes; mount it for /v1/x/tunnels and
// /v1/x/tunnels/... with the full request path preserved.
func (r *Registry) Public() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /v1/x/tunnels", r.secured(r.serveList))
	m.HandleFunc("GET /v1/x/tunnels/connect", r.secured(r.serveConnect))
	m.HandleFunc("GET /v1/x/tunnels/{id}/streams/{stream}", r.secured(r.serveStream))
	m.HandleFunc("POST /v1/x/tunnels/{id}/sessions/{sessionId}", r.secured(r.serveAttach))
	m.HandleFunc("DELETE /v1/x/tunnels/{id}", r.secured(r.serveDelete))
	m.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { fail(w, contract.ErrNotFound) })
	return m
}

// Internal serves the agent route; mount it for
// /internal/v1/sessions/{sessionId}/tunnels/{tunnelId}.
func (r *Registry) Internal() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /internal/v1/sessions/{sessionId}/tunnels/{tunnelId}", r.serveAgent)
	m.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { fail(w, contract.ErrNotFound) })
	return m
}

// List returns the project's open tunnels, oldest first, marking those the
// key may attach.
func (r *Registry) List(projectID, keyID string) []Info {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []Info{}
	for _, t := range r.tunnels {
		if t.project == projectID {
			i := t.info()
			i.Attachable = t.attachableBy(keyID)
			out = append(out, i)
		}
	}
	slices.SortFunc(out, func(a, b Info) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// info copies the tunnel's description; the caller holds Registry.mu.
func (t *tunnel) info() Info {
	return Info{ID: t.id, Name: t.name, Port: t.port, SessionID: t.sessionID, CreatedAt: t.created,
		Attached: append([]string{}, t.attached...), Shared: t.shared, Attachable: true}
}

func (t *tunnel) attachableBy(keyID string) bool { return t.shared || (keyID != "" && keyID == t.key) }

// lookup finds a project's open tunnel. Another project's tunnel is not found.
func (r *Registry) lookup(projectID, tunnelID string) (*tunnel, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.tunnels[tunnelID]
	if t == nil || t.project != projectID {
		return nil, fmt.Errorf("tunnel %q: %w", tunnelID, contract.ErrNotFound)
	}
	return t, nil
}

// Attach makes a running session of the project carry the tunnel's port on
// loopback. Only the key that opened the tunnel may attach it, unless it was
// opened shared: pages in the session can reach the developer's app. Attaching
// again is harmless. If another tunnel of the project held that port in the
// session, it loses the session.
func (r *Registry) Attach(ctx context.Context, projectID, keyID, tunnelID, sessionID string) (Info, error) {
	t, err := r.lookup(projectID, tunnelID)
	if err != nil {
		return Info{}, err
	}
	if !t.attachableBy(keyID) {
		return Info{}, fmt.Errorf("tunnel %q: %w", tunnelID, ErrNotOwner)
	}
	if !wsrelay.TargetID(sessionID) {
		return Info{}, fmt.Errorf("session %q: %w", sessionID, contract.ErrNotFound)
	}
	agentURL, token, err := r.sessions.Agent(ctx, projectID, sessionID)
	if err != nil {
		return Info{}, fmt.Errorf("resolve session %s: %w", sessionID, err)
	}
	body, err := json.Marshal(contract.TunnelTarget{TunnelID: t.id})
	if err != nil {
		return Info{}, fmt.Errorf("encode tunnel target: %w", err)
	}
	if err := r.agentCall(ctx, http.MethodPut, agentURL, token, t.port, "", body); err != nil {
		return Info{}, err
	}
	r.mu.Lock()
	if r.tunnels[t.id] != t {
		r.mu.Unlock()
		// The tunnel closed while the agent was starting its listener.
		r.detachOne(ctx, t, sessionID)
		return Info{}, fmt.Errorf("tunnel %q: %w", tunnelID, contract.ErrNotFound)
	}
	if !slices.Contains(t.attached, sessionID) {
		t.attached = append(t.attached, sessionID)
	}
	var displaced []*tunnel
	for _, o := range r.tunnels {
		if o != t && o.project == t.project && o.port == t.port {
			if i := slices.Index(o.attached, sessionID); i >= 0 {
				o.attached = slices.Delete(o.attached, i, i+1)
				displaced = append(displaced, o)
			}
		}
	}
	info := t.info()
	r.mu.Unlock()
	r.log.Info("tunnel attached", "tunnelId", t.id, "sessionId", sessionID, "port", t.port)
	t.send(control{Type: "attached", SessionID: sessionID})
	for _, o := range displaced {
		o.send(control{Type: "detached", SessionID: sessionID, Message: "another tunnel now serves this port in the session"})
	}
	return info, nil
}

// agentCall starts (PUT) or stops (DELETE) a loopback listener in a session.
func (r *Registry) agentCall(ctx context.Context, method, agentURL, token string, port int, tunnelID string, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, agentTimeout)
	defer cancel()
	target := strings.TrimSuffix(agentURL, "/") + contract.AgentPathTunnels + strconv.Itoa(port)
	if tunnelID != "" {
		target += "?tunnelId=" + tunnelID
	}
	// agentURL comes from the control plane's own session records, not from clients.
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body)) //nolint:gosec // G704: trusted agent address
	if err != nil {
		return fmt.Errorf("agent request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.agents.Do(req) //nolint:gosec // G704: trusted agent address
	if err != nil {
		// The URL carries no credentials; the error still stays out of client responses.
		return fmt.Errorf("%w: agent unreachable", errAgent)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusConflict:
		return ErrPortUnavailable
	default:
		return fmt.Errorf("%w: agent answered HTTP %d", errAgent, resp.StatusCode)
	}
}

// detachOne asks a session's agent to stop listening for this tunnel. It is
// best effort: a session that ended has no listener left anyway.
func (r *Registry) detachOne(ctx context.Context, t *tunnel, sessionID string) {
	agentURL, token, err := r.sessions.Agent(ctx, t.project, sessionID)
	if err != nil {
		return
	}
	if err := r.agentCall(ctx, http.MethodDelete, agentURL, token, t.port, t.id, nil); err != nil {
		r.log.Debug("tunnel detach failed", "tunnelId", t.id, "sessionId", sessionID, "error", err)
	}
}

// remove takes a tunnel out of the registry, ends its streams and detaches it
// from its sessions in the background.
func (r *Registry) remove(t *tunnel) {
	r.mu.Lock()
	if r.tunnels[t.id] != t {
		r.mu.Unlock()
		t.cancel()
		return
	}
	delete(r.tunnels, t.id)
	sessions := t.attached
	t.attached = nil
	if !r.closed && len(sessions) > 0 {
		r.wg.Go(func() {
			ctx, cancel := context.WithTimeout(r.ctx, agentTimeout)
			defer cancel()
			for _, s := range sessions {
				r.detachOne(ctx, t, s)
			}
		})
	}
	r.mu.Unlock()
	t.cancel()
	r.log.Info("tunnel closed", "tunnelId", t.id, "projectId", t.project)
}

// send writes one control message; a failed write ends the tunnel.
func (t *tunnel) send(m control) {
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(t.ctx, writeTimeout)
	defer cancel()
	if err := t.ctrl.Write(ctx, websocket.MessageText, b); err != nil {
		t.cancel()
	}
}

// caller is an authenticated request's project and API key ID.
type caller struct{ project, key string }

func (r *Registry) secured(fn func(http.ResponseWriter, *http.Request, caller)) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		project, key, err := r.authenticate(req)
		if err != nil || project == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			fail(w, contract.ErrUnauthorized)
			return
		}
		fn(w, req, caller{project, key})
	}
}

func (r *Registry) serveList(w http.ResponseWriter, _ *http.Request, c caller) {
	writeJSON(w, http.StatusOK, r.List(c.project, c.key))
}

func (r *Registry) serveAttach(w http.ResponseWriter, req *http.Request, c caller) {
	info, err := r.Attach(req.Context(), c.project, c.key, req.PathValue("id"), req.PathValue("sessionId"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (r *Registry) serveDelete(w http.ResponseWriter, req *http.Request, c caller) {
	t, err := r.lookup(c.project, req.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	// Tell the CLI not to reconnect, then end the tunnel. A CLI that does not
	// answer the close handshake within a second is cut off.
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_ = t.ctrl.Close(closedByAPI, "tunnel closed through the API")
	}()
	timer := time.NewTimer(time.Second)
	select {
	case <-closed:
	case <-timer.C:
	}
	timer.Stop()
	r.remove(t)
	<-closed
	w.WriteHeader(http.StatusNoContent)
}

// validName accepts a short printable label.
func validName(s string) bool {
	if len(s) > maxNameLen {
		return false
	}
	for _, c := range s {
		if !unicode.IsPrint(c) {
			return false
		}
	}
	return true
}

// validPort reports whether a session can serve port on loopback.
func validPort(port int) bool {
	return port >= 1024 && port <= 65535 && port != contract.AgentPort && port != 9222
}

func (r *Registry) serveConnect(w http.ResponseWriter, req *http.Request, c caller) {
	project := c.project
	q := req.URL.Query()
	port, err := strconv.Atoi(q.Get("port"))
	if err != nil || !validPort(port) {
		badRequest(w, "port must be a number from 1024 to 65535 other than 9222 and 9223")
		return
	}
	name := q.Get("name")
	if name == "" {
		name = "localhost:" + strconv.Itoa(port)
	}
	if !validName(name) {
		badRequest(w, "name must be at most 128 printable characters")
		return
	}
	sessionID := q.Get("sessionId")
	if sessionID != "" && !wsrelay.TargetID(sessionID) {
		badRequest(w, "invalid sessionId")
		return
	}
	if !wsrelay.Upgrade(req) {
		badRequest(w, "WebSocket upgrade required")
		return
	}
	if err := r.admit(project); err != nil {
		fail(w, err)
		return
	}
	conn, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(64 << 10)
	ctx, cancel := context.WithCancel(r.ctx)
	shared := q.Get("share") == "1" || q.Get("share") == "true"
	t := &tunnel{id: uuid.NewString(), project: project, key: c.key, shared: shared, name: name, sessionID: sessionID, port: port,
		created: time.Now().UTC(), ctx: ctx, cancel: cancel, ctrl: conn, streams: map[uint64]*stream{}}
	if err := r.register(t); err != nil {
		cancel()
		_ = conn.Close(websocket.StatusTryAgainLater, err.Error())
		return
	}
	defer conn.CloseNow() //nolint:errcheck // teardown
	defer r.remove(t)
	r.replace(q.Get("replaces"), t)
	r.log.Info("tunnel opened", "tunnelId", t.id, "projectId", project, "port", port)
	t.send(control{Type: "ready", TunnelID: t.id, Name: name, Port: port})
	if !r.track(func() { r.readControl(t) }) || !r.track(func() { r.ping(t) }) {
		return
	}
	if sessionID != "" {
		if _, err := r.Attach(ctx, project, t.key, t.id, sessionID); err != nil {
			t.send(control{Type: "attachFailed", SessionID: sessionID, Message: publicMessage(err)})
		}
	}
	<-ctx.Done()
}

// admit checks the project's tunnel cap before the upgrade, so the CLI gets an
// HTTP status it can act on.
func (r *Registry) admit(project string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return errClosed
	}
	n := 0
	for _, t := range r.tunnels {
		if t.project == project {
			n++
		}
	}
	if n >= maxTunnels {
		return errTooMany
	}
	return nil
}

func (r *Registry) register(t *tunnel) error {
	if err := r.admit(t.project); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tunnels[t.id] = t
	return nil
}

// replace ends the tunnel a reconnecting CLI had before (its control channel
// may not have failed on this side yet), so the new one does not sit beside
// it. Only the key that opened the old tunnel can replace it.
func (r *Registry) replace(old string, t *tunnel) {
	if old == "" || old == t.id {
		return
	}
	r.mu.Lock()
	prev := r.tunnels[old]
	r.mu.Unlock()
	if prev == nil || prev.project != t.project || prev.key != t.key {
		return
	}
	r.remove(prev)
	_ = prev.ctrl.CloseNow()
	r.log.Info("tunnel replaced", "tunnelId", prev.id, "by", t.id)
}

// track runs fn as a goroutine the registry owns, unless it is closed.
func (r *Registry) track(fn func()) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	r.wg.Go(fn)
	return true
}

// readControl handles the CLI's messages until the control channel ends.
func (r *Registry) readControl(t *tunnel) {
	defer t.cancel()
	for {
		_, data, err := t.ctrl.Read(t.ctx)
		if err != nil {
			return
		}
		var m control
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if m.Type == "refused" {
			r.mu.Lock()
			s := t.streams[m.Stream]
			delete(t.streams, m.Stream)
			r.mu.Unlock()
			if s != nil {
				s.conn <- nil
			}
		}
	}
}

// ping keeps the control channel alive and ends the tunnel when the CLI stops
// answering.
func (r *Registry) ping(t *tunnel) {
	tick := time.NewTicker(r.pingInterval)
	defer tick.Stop()
	for {
		select {
		case <-t.ctx.Done():
			return
		case <-tick.C:
		}
		ctx, cancel := context.WithTimeout(t.ctx, r.pingTimeout)
		err := t.ctrl.Ping(ctx)
		cancel()
		if err != nil {
			t.cancel()
			return
		}
	}
}

// serveAgent pairs one browser connection, carried by the session agent, with
// a data stream from the CLI.
func (r *Registry) serveAgent(w http.ResponseWriter, req *http.Request) {
	sessionID, tunnelID := req.PathValue("sessionId"), req.PathValue("tunnelId")
	if !wsrelay.Upgrade(req) {
		badRequest(w, "WebSocket upgrade required")
		return
	}
	token := bearer(req)
	if token == "" {
		fail(w, contract.ErrUnauthorized)
		return
	}
	project, err := r.sessions.AgentProject(req.Context(), sessionID, token)
	if err != nil {
		fail(w, fmt.Errorf("agent token: %w", contract.ErrUnauthorized))
		return
	}
	t, s, secret, err := r.openStream(project, tunnelID, sessionID)
	if err != nil {
		fail(w, err)
		return
	}
	defer r.endStream(t, s)
	agent, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	agent.SetReadLimit(dataReadLimit)
	defer agent.CloseNow() //nolint:errcheck // teardown
	t.send(control{Type: "open", Stream: s.id, Token: secret})
	timer := time.NewTimer(r.pairTimeout)
	defer timer.Stop()
	var cli *websocket.Conn
	claimed := false
	select {
	case cli = <-s.conn:
		claimed = true
	case <-timer.C:
	case <-t.ctx.Done():
	}
	if !claimed && !r.expire(t, s) {
		// The CLI claimed the stream just before the deadline; its connection
		// (or nil, if its handshake failed) is already on the way.
		cli = <-s.conn
	}
	if cli == nil {
		_ = agent.Close(websocket.StatusTryAgainLater, "the developer machine did not accept the connection")
		return
	}
	relay(t.ctx, agent, cli)
}

// openStream registers a browser connection on an attached tunnel.
func (r *Registry) openStream(project, tunnelID, sessionID string) (*tunnel, *stream, string, error) {
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	secret := base64.RawURLEncoding.EncodeToString(raw[:])
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.tunnels[tunnelID]
	if t == nil || t.project != project || !slices.Contains(t.attached, sessionID) {
		return nil, nil, "", fmt.Errorf("tunnel %q for session %s: %w", tunnelID, sessionID, contract.ErrNotFound)
	}
	if t.active >= r.maxStreams {
		return nil, nil, "", errStreamsCap
	}
	t.next++
	s := &stream{id: t.next, hash: sha256.Sum256([]byte(secret)), conn: make(chan *websocket.Conn, 1), done: make(chan struct{})}
	t.streams[s.id] = s
	t.active++
	return t, s, secret, nil
}

// expire withdraws a stream nobody has claimed yet, so its secret stops
// working. It reports false when the CLI already claimed it.
func (r *Registry) expire(t *tunnel, s *stream) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t.streams[s.id] != s {
		return false
	}
	delete(t.streams, s.id)
	return true
}

func (r *Registry) endStream(t *tunnel, s *stream) {
	r.mu.Lock()
	if t.streams[s.id] == s {
		delete(t.streams, s.id)
	}
	t.active--
	r.mu.Unlock()
	close(s.done)
}

// serveStream accepts the CLI's data WebSocket for one waiting stream. The
// per-stream secret is single use and compared in constant time.
func (r *Registry) serveStream(w http.ResponseWriter, req *http.Request, c caller) {
	project := c.project
	if !wsrelay.Upgrade(req) {
		badRequest(w, "WebSocket upgrade required")
		return
	}
	n, err := strconv.ParseUint(req.PathValue("stream"), 10, 64)
	if err != nil {
		fail(w, contract.ErrNotFound)
		return
	}
	presented := sha256.Sum256([]byte(req.URL.Query().Get("token")))
	r.mu.Lock()
	t := r.tunnels[req.PathValue("id")]
	var s *stream
	if t != nil && t.project == project {
		s = t.streams[n]
	}
	if s == nil {
		r.mu.Unlock()
		fail(w, contract.ErrNotFound)
		return
	}
	if subtle.ConstantTimeCompare(presented[:], s.hash[:]) != 1 {
		r.mu.Unlock()
		fail(w, contract.ErrUnauthorized)
		return
	}
	delete(t.streams, n)
	r.mu.Unlock()
	conn, err := websocket.Accept(w, req, nil)
	if err != nil {
		s.conn <- nil
		return
	}
	conn.SetReadLimit(dataReadLimit)
	defer conn.CloseNow() //nolint:errcheck // teardown
	s.conn <- conn
	<-s.done
}

// relay copies messages both ways until one side ends, then closes the other
// side the same way: a normal close stays normal, so the far end sees EOF
// after the last byte.
func relay(ctx context.Context, a, b *websocket.Conn) {
	var wg sync.WaitGroup
	half := func(dst, src *websocket.Conn) {
		srcFailed, err := wsrelay.Copy(ctx, dst, src, nil, nil)
		if srcFailed && websocket.CloseStatus(err) == websocket.StatusNormalClosure {
			_ = dst.Close(websocket.StatusNormalClosure, "")
			return
		}
		_ = dst.CloseNow()
		_ = src.CloseNow()
	}
	wg.Go(func() { half(a, b) })
	wg.Go(func() { half(b, a) })
	wg.Wait()
}

func bearer(r *http.Request) string {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if ok && strings.EqualFold(scheme, "Bearer") {
		return token
	}
	return ""
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func badRequest(w http.ResponseWriter, message string) {
	wsrelay.HTTPError(w, http.StatusBadRequest, message)
}

// status maps an error to its HTTP status, in one place.
func status(err error) int {
	switch {
	case errors.Is(err, contract.ErrUnauthorized):
		return http.StatusUnauthorized
	case errors.Is(err, contract.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrNotOwner):
		return http.StatusForbidden
	case errors.Is(err, contract.ErrNotRunning), errors.Is(err, ErrPortUnavailable):
		return http.StatusConflict
	case errors.Is(err, errTooMany):
		return http.StatusTooManyRequests
	case errors.Is(err, errStreamsCap), errors.Is(err, errClosed):
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadGateway
	}
}

// publicMessage is the client-facing text for err; it never includes agent
// addresses or tokens.
func publicMessage(err error) string {
	switch status(err) {
	case http.StatusUnauthorized:
		return "Unauthorized"
	case http.StatusNotFound:
		return "resource not found"
	case http.StatusForbidden:
		return ErrNotOwner.Error()
	case http.StatusConflict:
		if errors.Is(err, ErrPortUnavailable) {
			return ErrPortUnavailable.Error()
		}
		return "session is not running"
	case http.StatusTooManyRequests:
		return errTooMany.Error()
	case http.StatusServiceUnavailable:
		if errors.Is(err, errStreamsCap) {
			return errStreamsCap.Error()
		}
		return errClosed.Error()
	default:
		return errAgent.Error()
	}
}

func fail(w http.ResponseWriter, err error) {
	wsrelay.HTTPError(w, status(err), publicMessage(err))
}
