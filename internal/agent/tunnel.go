// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/coder/websocket"
)

// maxTunnelPorts caps the loopback listeners one session serves.
const maxTunnelPorts = 32

// tunnels serves developer tunnels inside the session: for each attached
// tunnel the agent listens on its port on loopback (127.0.0.1, and ::1 when
// free), and carries every connection Chromium makes there to the control
// plane's internal listener, which relays it to the developer's machine.
// Listeners end with the session.
type tunnels struct {
	ctx     context.Context
	cancel  context.CancelFunc
	idMu    sync.RWMutex
	session string
	token   string
	control *url.URL
	log     *slog.Logger
	wg      sync.WaitGroup

	mu    sync.Mutex
	ports map[int]*loopback
}

// loopback is one port's listeners. target is the tunnel id connections go
// to; a PUT for a listening port retargets it.
type loopback struct {
	target atomic.Pointer[string]
	stop   context.CancelFunc
}

var (
	errTunnelPort  = errors.New("port is below 1024 or reserved by the session agent")
	errTunnelInUse = errors.New("port is already in use inside the session")
	errTunnelLimit = errors.New("too many tunnels in this session")
	errTunnelEnded = errors.New("session is ending")
)

func newTunnels(ctx context.Context, cfg config.Agent, log *slog.Logger) *tunnels {
	ctx, cancel := context.WithCancel(ctx)
	return &tunnels{ctx: ctx, cancel: cancel, session: cfg.ID, token: cfg.Token, control: cfg.Control, log: log, ports: map[int]*loopback{}}
}

// retarget switches the identity tunnels authenticate with (a claimed pooled agent).
func (t *tunnels) retarget(session, token string) {
	t.idMu.Lock()
	defer t.idMu.Unlock()
	t.session, t.token = session, token
}

// close stops every listener and connection and waits for them.
func (t *tunnels) close() {
	t.cancel()
	t.wg.Wait()
}

// active reports whether a tunnel listens on port; the egress proxy lets
// Chromium reach exactly these loopback ports.
func (t *tunnels) active(port int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ports[port] != nil
}

// serve handles AgentPathTunnels + port.
func (t *tunnels) serve(w http.ResponseWriter, r *http.Request, rest string) {
	port, err := strconv.Atoi(rest)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != rest {
		wsrelay.HTTPError(w, http.StatusBadRequest, "Invalid port")
		return
	}
	switch r.Method {
	case http.MethodPut:
		var body contract.TunnelTarget
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil || !wsrelay.TargetID(body.TunnelID) {
			wsrelay.HTTPError(w, http.StatusBadRequest, "Invalid tunnel target")
			return
		}
		if err := t.listen(port, body.TunnelID); err != nil {
			wsrelay.HTTPError(w, http.StatusConflict, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodDelete:
		t.remove(port, r.URL.Query().Get("tunnelId"))
		w.WriteHeader(http.StatusNoContent)
	default:
		wsrelay.HTTPError(w, http.StatusMethodNotAllowed, "PUT or DELETE required")
	}
}

// listen starts the port's loopback listeners, or retargets them.
func (t *tunnels) listen(port int, tunnelID string) error {
	if port < 1024 || port == debugPort || port == contract.AgentPort {
		return errTunnelPort
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ctx.Err() != nil {
		return errTunnelEnded
	}
	if lb := t.ports[port]; lb != nil {
		lb.target.Store(&tunnelID)
		return nil
	}
	if len(t.ports) >= maxTunnelPorts {
		return errTunnelLimit
	}
	var lc net.ListenConfig
	p := strconv.Itoa(port)
	ln4, err := lc.Listen(t.ctx, "tcp4", "127.0.0.1:"+p)
	if err != nil {
		return errTunnelInUse
	}
	lns := []net.Listener{ln4}
	// IPv6 loopback is optional: Chromium falls back to 127.0.0.1.
	if ln6, err := lc.Listen(t.ctx, "tcp6", "[::1]:"+p); err == nil {
		lns = append(lns, ln6)
	}
	ctx, stop := context.WithCancel(t.ctx)
	lb := &loopback{stop: stop}
	lb.target.Store(&tunnelID)
	t.ports[port] = lb
	for _, ln := range lns {
		t.wg.Go(func() { t.accept(ctx, ln, lb) })
	}
	t.log.Info("developer tunnel listening", "port", port)
	return nil
}

// remove stops a port's listeners and its connections. With tunnelID set it
// only stops them while they still serve that tunnel.
func (t *tunnels) remove(port int, tunnelID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	lb := t.ports[port]
	if lb == nil || (tunnelID != "" && *lb.target.Load() != tunnelID) {
		return
	}
	delete(t.ports, port)
	lb.stop()
}

func (t *tunnels) accept(ctx context.Context, ln net.Listener, lb *loopback) {
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	defer ln.Close() //nolint:errcheck // listener teardown
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			// Out of descriptors or similar: back off instead of spinning.
			select {
			case <-ctx.Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
			continue
		}
		id := *lb.target.Load()
		t.wg.Go(func() { t.carry(ctx, conn, id) })
	}
}

// carry relays one browser connection through the control plane. When the
// control plane refuses it (tunnel gone, not attached), the browser sees a
// reset at once rather than a hang.
func (t *tunnels) carry(ctx context.Context, conn net.Conn, tunnelID string) {
	defer conn.Close() //nolint:errcheck // per connection
	u := *t.control
	u.Scheme = map[string]string{"http": "ws", "https": "wss"}[u.Scheme]
	u.Path, u.RawPath, u.RawQuery, u.Fragment = "", "", "", ""
	t.idMu.RLock()
	session, token := t.session, t.token
	t.idMu.RUnlock()
	target := u.String() + "/internal/v1/sessions/" + url.PathEscape(session) + "/tunnels/" + url.PathEscape(tunnelID)
	ws, err := wsrelay.Dial(ctx, target, token, nil)
	if err != nil {
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.SetLinger(0)
		}
		t.log.Warn("developer tunnel unavailable", "tunnelId", tunnelID, "error", err)
		return
	}
	defer ws.CloseNow() //nolint:errcheck // teardown
	bridgeTCP(ctx, conn, ws)
}

// bridgeTCP copies bytes between a TCP connection and a tunnel data
// WebSocket until either ends. EOF from TCP becomes a normal close and a
// normal close becomes EOF, so the last bytes always arrive.
func bridgeTCP(ctx context.Context, conn net.Conn, ws *websocket.Conn) {
	nc := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	var wg sync.WaitGroup
	wg.Go(func() {
		_, _ = io.CopyBuffer(nc, struct{ io.Reader }{conn}, make([]byte, 32<<10))
		// Close the WebSocket itself, not nc: nc.Close cancels the pending read
		// first, which can drop the connection before the close frame is sent.
		_ = ws.Close(websocket.StatusNormalClosure, "")
	})
	_, _ = io.CopyBuffer(struct{ io.Writer }{conn}, nc, make([]byte, 32<<10))
	_ = conn.Close()
	wg.Wait()
}
