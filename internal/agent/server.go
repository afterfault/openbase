// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/version"
	"github.com/coder/websocket"
)

// debugPort is Chromium's remote debugging port, bound to loopback.
const debugPort = 9222

const debugHTTP = "http://127.0.0.1:9222"
const debugWS = "ws://127.0.0.1:9222"

type browserVersion struct {
	Browser   string
	UserAgent string `json:"User-Agent"`
	Endpoint  string `json:"webSocketDebuggerUrl"`
}

type api struct {
	mu        sync.RWMutex
	id        string
	auth      [sha256.Size]byte
	ready     atomic.Pointer[browserVersion]
	state     *state
	downloads *downloadGuard
	// warm is set while the agent belongs to a warm pool; self is the
	// self-connect listener, whose key a claim replaces.
	warm *warmSlot
	self *selfConnect
	// seeded is set once a live fork's state was written (AgentPathSeed).
	seeded atomic.Bool
	// started is closed the first time Chromium becomes ready, so a health
	// request can wait for it instead of the control plane polling.
	started     chan struct{}
	startedOnce sync.Once
	// lastCDP is when a client last connected or sent a CDP message
	// (UnixNano); idle sleep reads it. Chromium's replies and events do not
	// count: a page with live updates would otherwise never sleep.
	lastCDP atomic.Int64
	// inflight holds each client connection's unanswered commands
	// (*inflight keys): a sandbox awaiting a reply is not idle.
	inflight sync.Map
	// audio is the session's audio server, nil unless it has audio.
	audio atomic.Pointer[audioServer]
	// camera is the session's camera, nil unless it has one.
	camera atomic.Pointer[cameraDevice]
	// grants holds the connection the session's permission grants live on.
	grants grants
	// warmCDP holds one pre-dialed idle WebSocket to Chromium's browser
	// endpoint so the first /cdp connection (including right after a
	// Firecracker memory-snapshot restore) skips dialing Chromium.
	warmCDPMu  sync.Mutex
	warmCDP    *warmCDPConn
	warmCDPReq chan string
}

type warmCDPConn struct {
	endpoint string
	conn     *websocket.Conn
	// raw is the socket under conn, to check it is still open (idleAlive).
	raw net.Conn
}

func (s *api) touchCDP() { s.lastCDP.Store(time.Now().UnixNano()) }

// healthWaitLimit caps how long GET /healthz?wait=1 holds a request open
// waiting for Chromium. It stays under the control plane's 2 s client timeout.
const healthWaitLimit = time.Second

func (s *api) markReady(v *browserVersion) {
	s.ready.Store(v)
	s.startedOnce.Do(func() {
		if s.started != nil {
			close(s.started)
		}
	})
}

// awaitReady waits up to healthWaitLimit for the first readiness when the
// request asks for it (?wait=1) and returns the current browser, or nil.
func (s *api) awaitReady(r *http.Request) *browserVersion {
	v := s.ready.Load()
	if v != nil || s.started == nil || r.URL.Query().Get("wait") != "1" {
		return v
	}
	timer := time.NewTimer(healthWaitLimit)
	defer timer.Stop()
	select {
	case <-s.started:
	case <-timer.C:
	case <-r.Context().Done():
	}
	return s.ready.Load()
}

func readJSON(ctx context.Context, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, debugHTTP+path, nil)
	if err != nil {
		return err
	}
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body
	if resp.StatusCode != 200 {
		return errors.New("browser discovery unavailable")
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
}

func pages(ctx context.Context) ([]contract.PageTarget, error) {
	var list []struct {
		contract.PageTarget
		Type string `json:"type"`
	}
	if err := readJSON(ctx, "/json/list", &list); err != nil {
		return nil, err
	}
	result := make([]contract.PageTarget, 0, len(list))
	for _, p := range list {
		if p.Type == "page" {
			result = append(result, p.PageTarget)
		}
	}
	return result, nil
}

func (s *api) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	presented := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	id, auth := s.identity()
	if subtle.ConstantTimeCompare(presented[:], auth[:]) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		wsrelay.HTTPError(w, 401, "Unauthorized")
		return
	}
	w.Header().Set(contract.AgentCapabilitiesHeader, strings.Join(contract.AgentCapabilities, ","))
	if r.URL.EscapedPath() == contract.AgentPathClaim {
		s.claim(w, r)
		return
	}
	if r.URL.EscapedPath() == contract.AgentPathRebind {
		s.rebind(w, r)
		return
	}
	if r.URL.EscapedPath() == contract.AgentPathSeed {
		s.seed(w, r)
		return
	}
	if r.URL.EscapedPath() == contract.AgentPathSnapshot && r.Method == http.MethodGet {
		s.snapshot(w, r)
		return
	}
	if r.URL.EscapedPath() == contract.AgentPathActivity && r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(contract.AgentActivity{IdleMS: s.idleMS()})
		return
	}
	if p := r.URL.EscapedPath(); strings.HasPrefix(p, contract.AgentPathAudio) {
		if a := s.audio.Load(); a != nil {
			a.serve(w, r, p)
		} else {
			wsrelay.HTTPError(w, http.StatusNotFound, errAudioOff.Error())
		}
		return
	}
	if p := r.URL.EscapedPath(); p == contract.AgentPathCamera || strings.HasPrefix(p, contract.AgentPathCamera+"/") {
		if c := s.camera.Load(); c != nil {
			c.serve(w, r, p)
		} else {
			wsrelay.HTTPError(w, http.StatusNotFound, errCameraOff.Error())
		}
		return
	}
	if r.URL.EscapedPath() == contract.AgentPathPermissions {
		s.permissions(w, r)
		return
	}
	if p := r.URL.EscapedPath(); p == contract.AgentPathActions || p == contract.AgentPathSeal || strings.HasPrefix(p, contract.AgentPathActions+"/") {
		if h := s.safeHold(); h != nil {
			h.serve(w, r, p)
		} else {
			wsrelay.HTTPError(w, http.StatusNotFound, "Safe-action mode is off for this session")
		}
		return
	}
	if p := r.URL.EscapedPath(); p == contract.AgentPathChallenges || strings.HasPrefix(p, contract.AgentPathChallenges+"/") {
		var c *challenges
		if s.state != nil {
			c = s.state.challenges.Load()
		}
		if c == nil {
			wsrelay.HTTPError(w, http.StatusServiceUnavailable, "the browser is not ready")
			return
		}
		c.serve(w, r, p)
		return
	}
	if s.state != nil && s.serveState(w, r, r.URL.EscapedPath()) {
		return
	}
	if r.Method != http.MethodGet {
		wsrelay.HTTPError(w, 405, "GET required")
		return
	}
	path := r.URL.EscapedPath()
	v := s.ready.Load()
	if v == nil && path == contract.AgentPathHealth {
		v = s.awaitReady(r)
	}
	if v == nil {
		wsrelay.HTTPError(w, 503, "Chromium unavailable")
		return
	}
	switch path {
	case contract.AgentPathHealth:
		var current browserVersion
		if err := readJSON(r.Context(), "/json/version", &current); err != nil || current.Endpoint != v.Endpoint {
			wsrelay.HTTPError(w, 503, "Chromium unavailable")
			return
		}
		w.WriteHeader(200)
	case contract.AgentPathInfo:
		list, err := pages(r.Context())
		if err != nil {
			wsrelay.HTTPError(w, 503, "Chromium unavailable")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(contract.AgentInfo{SessionID: id, AgentVersion: version.Version,
			BrowserVersion: v.Browser, UserAgent: v.UserAgent, Pages: list, Capabilities: contract.AgentCapabilities})
	case contract.AgentPathBrowserCDP:
		s.proxy(w, r, v.Endpoint, nil)
	default:
		id, ok := strings.CutPrefix(path, contract.AgentPathPageCDP)
		if !ok || !wsrelay.TargetID(id) {
			wsrelay.HTTPError(w, http.StatusNotFound, "Unknown agent endpoint")
			return
		}
		s.proxy(w, r, debugWS+"/devtools/page/"+id, nil)
	}
}

func (s *api) proxy(w http.ResponseWriter, r *http.Request, endpoint string, accept *websocket.AcceptOptions) {
	if !wsrelay.Upgrade(r) {
		wsrelay.HTTPError(w, 400, "WebSocket upgrade required")
		return
	}
	if g := s.downloads; g != nil {
		// Deferred first so it runs after both sockets are closed.
		g.opened()
		defer g.closed()
	}
	up, err := s.dialUpstream(r.Context(), endpoint)
	if err != nil {
		wsrelay.HTTPError(w, 502, "Chromium target unavailable")
		return
	}
	defer up.CloseNow() //nolint:errcheck // teardown
	client, err := websocket.Accept(w, r, accept)
	if err != nil {
		return
	}
	client.SetReadLimit(wsrelay.ReadLimit)
	defer client.CloseNow() //nolint:errcheck // teardown
	s.touchCDP()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var workers sync.WaitGroup
	var onDownload func(string)
	if s.downloads != nil {
		onDownload = s.downloads.clientBehavior
	}
	// Wire timing pairs this connection's commands with its replies only.
	timing := &connTiming{st: s.state}
	pending := &inflight{}
	s.inflight.Store(pending, struct{}{})
	defer s.inflight.Delete(pending)
	workers.Go(func() {
		observe := func() wsrelay.Tap {
			var t wsrelay.Tap
			if s.state != nil {
				t = timing.tap()
			}
			return bothTaps{t, pending.tap()}
		}
		_, _ = wsrelay.Copy(ctx, client, up, nil, observe)
		cancel()
	})
	workers.Go(func() {
		// Every CDP client reaches Chromium here, through the gateway or as a
		// self-connect client, so commands that would bypass the navigation
		// policy are checked here.
		filter := s.state.cdpFilter(onDownload, timing)
		counted := func(msg []byte) ([]byte, []byte) {
			forward, reply := filter(msg)
			if forward != nil {
				pending.sent(forward)
			}
			return forward, reply
		}
		_, _ = wsrelay.FilterCopy(ctx, up, client, s.touchCDP, nil, counted, s.state.cdpOversize)
		cancel()
	})
	workers.Wait()
}

// call performs one command on the supervisor's private browser connection.
func call(ctx context.Context, conn *websocket.Conn, id int, method string, params any, out any) error {
	msg, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return err
	}
	if err = conn.Write(ctx, websocket.MessageText, msg); err != nil {
		return err
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var reply struct {
			ID     int
			Result json.RawMessage
			Error  json.RawMessage
		}
		if err := json.Unmarshal(data, &reply); err != nil {
			return err
		}
		if reply.ID != id {
			continue
		}
		if reply.Error != nil {
			return errors.New("Chromium rejected " + method)
		}
		if out != nil {
			return json.Unmarshal(reply.Result, out)
		}
		return nil
	}
}

func prepareBrowser(ctx context.Context, viewport contract.Viewport) (*browserVersion, error) {
	var v browserVersion
	if err := readJSON(ctx, "/json/version", &v); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(v.Endpoint, debugWS+"/devtools/browser/") {
		return nil, errors.New("invalid Chromium endpoint")
	}
	conn, err := wsrelay.Dial(ctx, v.Endpoint, "", nil)
	if err != nil {
		return nil, err
	}
	defer conn.CloseNow() //nolint:errcheck // private startup probe
	list, err := pages(ctx)
	if err != nil || len(list) == 0 {
		return nil, errors.New("waiting for first page")
	}
	var window struct {
		WindowID int `json:"windowId"`
	}
	if err := call(ctx, conn, 1, "Browser.getWindowForTarget", map[string]any{"targetId": list[0].ID}, &window); err != nil {
		return nil, err
	}
	// Set the content area in CSS pixels; browser decorations differ across releases.
	err = call(ctx, conn, 2, "Browser.setContentsSize", map[string]any{"windowId": window.WindowID, "width": viewport.Width, "height": viewport.Height}, nil)
	return &v, err
}

func (s *api) safeHold() *safeHold {
	if s.state == nil {
		return nil
	}
	return s.state.safe.Load()
}

// primeWarmCDP opens one idle WebSocket to Chromium's browser endpoint so the
// next /cdp client skips the local WebSocket handshake.
func (s *api) primeWarmCDP(ctx context.Context, endpoint string) {
	if endpoint == "" {
		return
	}
	dialCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var raw net.Conn
	dialCtx = httptrace.WithClientTrace(dialCtx, &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { raw = i.Conn }})
	conn, err := wsrelay.Dial(dialCtx, endpoint, "", nil)
	if err != nil {
		return
	}
	s.warmCDPMu.Lock()
	old := s.warmCDP
	if ctx.Err() != nil {
		s.warmCDPMu.Unlock()
		_ = conn.CloseNow()
		return
	}
	s.warmCDP = &warmCDPConn{endpoint: endpoint, conn: conn, raw: raw}
	s.warmCDPMu.Unlock()
	if old != nil {
		_ = old.conn.CloseNow()
	}
}

// takeWarmCDP returns the pre-dialed connection to endpoint, or nil when there
// is none or it has died, so the caller dials a fresh one.
func (s *api) takeWarmCDP(endpoint string) *websocket.Conn {
	s.warmCDPMu.Lock()
	var warm *warmCDPConn
	if s.warmCDP != nil && s.warmCDP.endpoint == endpoint {
		warm = s.warmCDP
		s.warmCDP = nil
	}
	s.warmCDPMu.Unlock()
	if warm == nil {
		return nil
	}
	if s.warmCDPReq != nil {
		select {
		case s.warmCDPReq <- endpoint:
		default:
		}
	}
	if !idleAlive(warm.raw) {
		_ = warm.conn.CloseNow()
		return nil
	}
	return warm.conn
}

func (s *api) dialUpstream(ctx context.Context, endpoint string) (*websocket.Conn, error) {
	if conn := s.takeWarmCDP(endpoint); conn != nil {
		return conn, nil
	}
	return wsrelay.Dial(ctx, endpoint, "", nil)
}

func (s *api) closeWarmCDP() {
	s.warmCDPMu.Lock()
	old := s.warmCDP
	s.warmCDP = nil
	s.warmCDPMu.Unlock()
	if old != nil {
		_ = old.conn.CloseNow()
	}
}

// warmCDPLoop replenishes the pre-dialed browser WebSocket after one is taken.
// An unclaimed warm agent replenishes at once (so probes before a snapshot leave
// a warm connection in memory); a claimed session waits so replenishment never
// competes with the first CDP commands.
func (s *api) warmCDPLoop(ctx context.Context) {
	defer s.closeWarmCDP()
	for {
		select {
		case <-ctx.Done():
			return
		case endpoint := <-s.warmCDPReq:
			if s.warm == nil || s.warm.claimed.Load() {
				timer := time.NewTimer(2 * time.Second)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
			// Only replenish if the endpoint is still the active browser's.
			if v := s.ready.Load(); v != nil && v.Endpoint == endpoint {
				s.primeWarmCDP(ctx, endpoint)
			}
		}
	}
}
