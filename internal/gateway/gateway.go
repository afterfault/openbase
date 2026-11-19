// Package gateway authenticates CDP connections and bridges them to session agents.
package gateway

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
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
}

// Gateway implements contract.Gateway.
type Gateway struct {
	opts     Options
	mu       sync.Mutex
	sessions map[string]map[*connection]bool // false during the upstream handshake
	releases uint64
	logs     logQueue
}

var _ contract.Gateway = (*Gateway)(nil)

type connection struct {
	stopOnce   sync.Once
	done       chan struct{}
	reason     contract.DisconnectReason
	cancelDial context.CancelFunc
}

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
	return &Gateway{opts: opts, sessions: make(map[string]map[*connection]bool), logs: logQueue{sink: opts.Logs}}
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

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Status  int    `json:"statusCode"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}{status, http.StatusText(status), message})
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
		writeError(w, 401, "Invalid connection credentials")
	case errors.Is(err, contract.ErrNotFound):
		writeError(w, 404, "Session not found")
	case errors.Is(err, contract.ErrNotRunning):
		writeError(w, 410, "Session is no longer running")
	default:
		writeError(w, 502, "Session directory unavailable")
	}
}

// reserve registers pending dials too. If release raced credential resolution,
// read the directory again so a stale target cannot slip through CloseSession.
func (g *Gateway) reserve(r *http.Request, c *connection) (contract.SessionTarget, error) {
	for {
		g.mu.Lock()
		epoch := g.releases
		g.mu.Unlock()
		target, err := g.resolve(r)
		if err != nil {
			return target, err
		}
		g.mu.Lock()
		if epoch == g.releases {
			if g.sessions[target.SessionID] == nil {
				g.sessions[target.SessionID] = make(map[*connection]bool)
			}
			g.sessions[target.SessionID][c] = false
			g.mu.Unlock()
			return target, nil
		}
		g.mu.Unlock()
		if err := r.Context().Err(); err != nil {
			return target, err
		}
	}
}

func (g *Gateway) remove(id string, c *connection) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.sessions[id], c)
	if len(g.sessions[id]) == 0 {
		delete(g.sessions, id)
	}
}

// ServeHTTP authenticates each WebSocket upgrade before contacting the session.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, ok := route(r.URL.EscapedPath())
	if !ok {
		writeError(w, 404, "Unknown CDP endpoint")
		return
	}
	if !wsrelay.Upgrade(r) {
		writeError(w, 400, "A WebSocket upgrade is required")
		return
	}
	dialCtx, cancel := context.WithCancel(r.Context())
	defer cancel()
	c := &connection{done: make(chan struct{}), cancelDial: cancel}
	target, err := g.reserve(r, c)
	if err != nil {
		directoryError(w, err)
		return
	}
	defer g.remove(target.SessionID, c)
	endpoint, err := url.Parse(target.AgentURL)
	if err != nil || endpoint.Host == "" || endpoint.User != nil || target.AgentToken == "" ||
		(endpoint.Scheme != "http" && endpoint.Scheme != "https") {
		writeError(w, 502, "Invalid session agent endpoint")
		return
	}
	endpoint.Scheme = "ws" + strings.TrimPrefix(endpoint.Scheme, "http")
	endpoint.Path, endpoint.RawPath, endpoint.RawQuery, endpoint.Fragment = strings.TrimRight(endpoint.Path, "/")+path, "", "", ""
	up, err := wsrelay.Dial(dialCtx, endpoint.String(), target.AgentToken)
	if err != nil {
		select {
		case <-c.done:
			directoryError(w, contract.ErrNotRunning)
		default:
			writeError(w, 502, "Session agent unavailable")
		}
		return
	}
	defer up.CloseNow() //nolint:errcheck // teardown
	client, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer client.CloseNow() //nolint:errcheck // teardown
	client.SetReadLimit(wsrelay.ReadLimit)
	g.mu.Lock()
	g.sessions[target.SessionID][c] = true
	g.mu.Unlock()
	id := rand.Text()
	if g.opts.Observer != nil {
		g.opts.Observer.ClientConnected(target.SessionID, id)
	}
	g.bridge(r.Context(), c, target.SessionID, path, client, up, []string{target.AgentToken, r.URL.Query().Get("signingKey"), r.URL.Query().Get("apiKey"), r.Header.Get("X-BB-API-Key")})
	// The last-client observer may synchronously query the count or release the session.
	g.remove(target.SessionID, c)
	if g.opts.Observer != nil {
		g.opts.Observer.ClientDisconnected(target.SessionID, id, c.reason)
	}
}

// CloseSession also cancels handshakes still contacting the agent.
func (g *Gateway) CloseSession(id string, reason contract.DisconnectReason) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.releases++
	for c := range g.sessions[id] {
		c.stop(reason)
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
