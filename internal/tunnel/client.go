// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// ClientOptions configure the developer-side tunnel client.
type ClientOptions struct {
	BaseURL, APIKey string // control plane http(s) base URL and project API key
	Port            int
	Host            string    // local host to dial, default 127.0.0.1
	Name, SessionID string    // optional label; optional session to bind and attach immediately
	Share           bool      // let other API keys of the project attach the tunnel
	Out             io.Writer // human status lines (tunnel id, attach events); never print the key
}

// Reconnect backoff; tunable in tests.
var (
	minBackoff = 500 * time.Millisecond
	maxBackoff = 30 * time.Second
)

const (
	dialTimeout  = 15 * time.Second
	localTimeout = 5 * time.Second
	// stableAfter resets the backoff once a connection has lasted this long.
	stableAfter = 30 * time.Second
)

// errFatal marks errors that reconnecting cannot fix.
type errFatal struct{ err error }

func (e errFatal) Error() string { return e.err.Error() }
func (e errFatal) Unwrap() error { return e.err }

type client struct {
	opts  ClientOptions
	base  *url.URL
	http  *http.Client
	outMu sync.Mutex
	last  string // the tunnel id of the previous connection, replaced on reconnect
}

// Run opens a tunnel and serves it until ctx is done. It reconnects with
// capped backoff when the control channel drops (each connection gets a new
// tunnel id; a tunnel bound to SessionID re-attaches). It returns nil when ctx
// ends and an error only for problems reconnecting cannot fix: invalid
// options, a rejected API key, or the tunnel being closed through the API.
func Run(ctx context.Context, opts ClientOptions) error {
	c, err := newClient(opts)
	if err != nil {
		return err
	}
	backoff := minBackoff
	for {
		started := time.Now()
		err := c.session(ctx)
		if ctx.Err() != nil {
			return nil
		}
		var fatal errFatal
		if errors.As(err, &fatal) {
			return fatal.err
		}
		if time.Since(started) > stableAfter {
			backoff = minBackoff
		}
		c.printf("Tunnel connection lost (%v); reconnecting in %s", err, backoff.Round(time.Millisecond))
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func newClient(opts ClientOptions) (*client, error) {
	base, err := url.Parse(opts.BaseURL)
	if err != nil || base.Host == "" || base.User != nil || (base.Scheme != "http" && base.Scheme != "https") {
		return nil, errors.New("tunnel: the control plane URL must be an http or https URL")
	}
	base.RawQuery, base.Fragment = "", ""
	base.Path = strings.TrimSuffix(base.Path, "/")
	base.RawPath = ""
	if strings.TrimSpace(opts.APIKey) == "" || strings.ContainsAny(opts.APIKey, "\r\n\x00") {
		return nil, errors.New("tunnel: an API key is required")
	}
	if !validPort(opts.Port) {
		return nil, errors.New("tunnel: port must be from 1024 to 65535 and not 9222 or 9223, because sessions serve it on loopback")
	}
	if !validName(opts.Name) {
		return nil, errors.New("tunnel: name must be at most 128 printable characters")
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	return &client{opts: opts, base: base, http: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (c *client) printf(format string, args ...any) {
	c.outMu.Lock()
	defer c.outMu.Unlock()
	_, _ = fmt.Fprintf(c.opts.Out, format+"\n", args...)
}

// dial opens a WebSocket on the control plane. On failure it returns the
// HTTP status the control plane answered, or 0 when it was not reached.
func (c *client) dial(ctx context.Context, path string, query url.Values) (*websocket.Conn, int, error) {
	u := *c.base
	u.Path += path
	u.RawQuery = query.Encode()
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	header := http.Header{}
	header.Set("X-BB-API-Key", c.opts.APIKey)
	conn, resp, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPClient: c.http, HTTPHeader: header}) //nolint:bodyclose // Dial owns the response body.
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		return nil, code, err
	}
	return conn, 0, nil
}

// session runs one control connection until it fails or ctx ends.
func (c *client) session(ctx context.Context) error {
	q := url.Values{"port": {strconv.Itoa(c.opts.Port)}}
	if c.opts.Name != "" {
		q.Set("name", c.opts.Name)
	}
	if c.opts.SessionID != "" {
		q.Set("sessionId", c.opts.SessionID)
	}
	if c.opts.Share {
		q.Set("share", "1")
	}
	if c.last != "" {
		q.Set("replaces", c.last)
	}
	conn, code, err := c.dial(ctx, "/v1/x/tunnels/connect", q)
	if err != nil {
		if code != 0 {
			switch code {
			case http.StatusUnauthorized, http.StatusForbidden:
				return errFatal{errors.New("tunnel: the control plane rejected the API key")}
			case http.StatusBadRequest:
				return errFatal{errors.New("tunnel: the control plane rejected the tunnel options")}
			case http.StatusNotFound:
				return errFatal{errors.New("tunnel: this control plane does not serve tunnels")}
			}
			return fmt.Errorf("control plane answered HTTP %d", code)
		}
		return errors.New("control plane unreachable")
	}
	conn.SetReadLimit(64 << 10)
	defer conn.CloseNow() //nolint:errcheck // teardown
	parent := ctx
	defer func() {
		if parent.Err() != nil {
			// Exiting: close cleanly so the control plane drops the tunnel
			// now rather than when a ping goes unanswered.
			closed := make(chan struct{})
			go func() {
				defer close(closed)
				_ = conn.Close(websocket.StatusNormalClosure, "tunnel client exiting")
			}()
			select {
			case <-closed:
			case <-time.After(time.Second):
			}
		}
	}()
	var streams sync.WaitGroup
	defer streams.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	streams.Go(func() { c.ping(ctx, conn, cancel) })
	var tunnelID string
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) == closedByAPI {
				c.printf("Tunnel %s was closed through the API", tunnelID)
				return errFatal{errors.New("tunnel: closed through the API")}
			}
			return errors.New("control channel closed")
		}
		var m control
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.Type {
		case "ready":
			tunnelID = m.TunnelID
			c.last = tunnelID
			c.printf("Tunnel %s open: sessions reach localhost:%d as this machine's %s", tunnelID, c.opts.Port, c.localLabel())
			if c.opts.SessionID == "" {
				c.printf("Attach it with POST /v1/x/tunnels/%s/sessions/<sessionId>", tunnelID)
			}
		case "open":
			if tunnelID != "" && m.Stream != 0 {
				streams.Go(func() { c.stream(ctx, conn, tunnelID, m) })
			}
		case "attached":
			c.printf("Attached to session %s", m.SessionID)
		case "detached":
			c.printf("Detached from session %s: %s", m.SessionID, m.Message)
		case "attachFailed":
			c.printf("Could not attach to session %s: %s", m.SessionID, m.Message)
		}
	}
}

func (c *client) ping(ctx context.Context, conn *websocket.Conn, fail context.CancelFunc) {
	tick := time.NewTicker(pingInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		pctx, cancel := context.WithTimeout(ctx, pingTimeout)
		err := conn.Ping(pctx)
		cancel()
		if err != nil {
			fail()
			return
		}
	}
}

func (c *client) localLabel() string {
	if c.opts.Host != "" {
		return net.JoinHostPort(c.opts.Host, strconv.Itoa(c.opts.Port))
	}
	return "localhost:" + strconv.Itoa(c.opts.Port)
}

// dialLocal reaches the developer's server. Without an explicit Host it tries
// 127.0.0.1 and then ::1, since some dev servers bind only one of them.
func (c *client) dialLocal(ctx context.Context) (net.Conn, error) {
	hosts := []string{"127.0.0.1", "::1"}
	if c.opts.Host != "" {
		hosts = []string{c.opts.Host}
	}
	d := net.Dialer{Timeout: localTimeout}
	var last error
	for _, h := range hosts {
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(h, strconv.Itoa(c.opts.Port)))
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}

// stream serves one browser connection: dial the local port, then open the
// data WebSocket and copy bytes both ways.
func (c *client) stream(ctx context.Context, ctrl *websocket.Conn, tunnelID string, m control) {
	refuse := func() {
		b, _ := json.Marshal(control{Type: "refused", Stream: m.Stream})
		wctx, cancel := context.WithTimeout(ctx, writeTimeout)
		defer cancel()
		_ = ctrl.Write(wctx, websocket.MessageText, b)
	}
	local, err := c.dialLocal(ctx)
	if err != nil {
		c.printf("A browser connection could not reach %s: nothing is listening there", c.localLabel())
		refuse()
		return
	}
	defer local.Close() //nolint:errcheck // per stream
	path := "/v1/x/tunnels/" + url.PathEscape(tunnelID) + "/streams/" + strconv.FormatUint(m.Stream, 10)
	ws, _, err := c.dial(ctx, path, url.Values{"token": {m.Token}})
	if err != nil {
		// The error text would contain the stream URL and its secret.
		c.printf("A browser connection could not be carried: data stream unavailable")
		refuse()
		return
	}
	defer ws.CloseNow() //nolint:errcheck // teardown
	bridge(ctx, local, ws)
}

// bridge copies bytes between a TCP connection and a data WebSocket until
// either ends. EOF from TCP becomes a normal WebSocket close and a normal close
// becomes EOF, so the last bytes always arrive. The anonymous structs hide
// ReadFrom/WriteTo so messages stay at most 32 KiB.
func bridge(ctx context.Context, conn net.Conn, ws *websocket.Conn) {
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
