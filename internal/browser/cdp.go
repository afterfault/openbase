// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package browser drives a session's Chromium over CDP on behalf of the MCP
// server: tabs, accessibility snapshots with element refs, input, screenshots,
// console and network capture, page checks and performance traces.
package browser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// ErrClosed means the browser connection ended, usually because the session did.
var ErrClosed = errors.New("browser connection closed (the session may have ended)")

// event is one CDP event.
type event struct {
	session, method string
	params          json.RawMessage
}

// Error is a CDP protocol error.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data"`
}

func (e *Error) Error() string {
	if e.Data != "" {
		return e.Message + ": " + e.Data
	}
	return e.Message
}

type reply struct {
	result json.RawMessage
	err    error
}

// transport carries whole CDP messages: a WebSocket, or a stream of
// NUL-terminated messages (a local browser reached through its daemon).
type transport interface {
	Read() ([]byte, error)
	Write(ctx context.Context, data []byte) error
	Close() error
}

type wsTransport struct{ ws *websocket.Conn }

func (t wsTransport) Read() ([]byte, error) {
	_, data, err := t.ws.Read(context.Background())
	return data, err
}

func (t wsTransport) Write(ctx context.Context, data []byte) error {
	return t.ws.Write(ctx, websocket.MessageText, data)
}

func (t wsTransport) Close() error { return t.ws.Close(websocket.StatusNormalClosure, "") }

// streamTransport is CDP over a byte stream, each message ended by a NUL,
// as Chrome's --remote-debugging-pipe speaks it.
type streamTransport struct {
	c   net.Conn
	r   *bufio.Reader
	wmu sync.Mutex
}

func (t *streamTransport) Read() ([]byte, error) {
	b, err := t.r.ReadBytes(0)
	if err != nil {
		return nil, err
	}
	return b[:len(b)-1], nil
}

func (t *streamTransport) Write(ctx context.Context, data []byte) error {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	if dl, ok := ctx.Deadline(); ok {
		_ = t.c.SetWriteDeadline(dl)
		defer func() { _ = t.c.SetWriteDeadline(time.Time{}) }()
	}
	_, err := t.c.Write(append(data, 0))
	return err
}

func (t *streamTransport) Close() error { return t.c.Close() }

// StreamDialer connects to endpoints that are not WebSocket URLs; local
// mode registers the one for its daemon.
type StreamDialer struct {
	Match func(endpoint string) bool
	Dial  func(ctx context.Context, endpoint string) (net.Conn, error)
}

var (
	dialersMu sync.Mutex
	dialers   []StreamDialer
)

// RegisterStreamDialer adds a way to reach endpoints that carry
// NUL-terminated CDP messages.
func RegisterStreamDialer(d StreamDialer) {
	dialersMu.Lock()
	defer dialersMu.Unlock()
	dialers = append(dialers, d)
}

func dialTransport(ctx context.Context, endpoint, token string) (transport, error) {
	dialersMu.Lock()
	list := append([]StreamDialer(nil), dialers...)
	dialersMu.Unlock()
	for _, d := range list {
		if d.Match(endpoint) {
			c, err := d.Dial(ctx, endpoint)
			if err != nil {
				return nil, err
			}
			return &streamTransport{c: c, r: bufio.NewReaderSize(c, 1<<20)}, nil
		}
	}
	ws, err := wsrelay.Dial(ctx, endpoint, token, nil)
	if err != nil {
		return nil, err
	}
	return wsTransport{ws}, nil
}

// conn is one browser-level CDP connection with flattened target sessions.
type conn struct {
	ws      transport
	next    atomic.Int64
	mu      sync.Mutex
	pending map[int64]chan reply
	closed  bool
	err     error
	done    chan struct{}
	events  func(event)
}

func dial(ctx context.Context, endpoint, token string, events func(event)) (*conn, error) {
	ws, err := dialTransport(ctx, endpoint, token)
	if err != nil {
		return nil, fmt.Errorf("connect to the session browser: %w", err)
	}
	c := &conn{ws: ws, pending: map[int64]chan reply{}, done: make(chan struct{}), events: events}
	go c.read() //nolint:gosec // the read loop outlives the dial; it ends when the socket closes
	return c, nil
}

// read is the only reader; it owns delivering replies and events. Event
// handlers run on this goroutine and must not wait for replies.
func (c *conn) read() {
	defer close(c.done)
	for {
		data, err := c.ws.Read()
		if err != nil {
			c.fail(ErrClosed)
			return
		}
		var m struct {
			ID        int64           `json:"id"`
			SessionID string          `json:"sessionId"`
			Method    string          `json:"method"`
			Params    json.RawMessage `json:"params"`
			Result    json.RawMessage `json:"result"`
			Error     *Error          `json:"error"`
		}
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if m.ID != 0 {
			c.mu.Lock()
			ch := c.pending[m.ID]
			delete(c.pending, m.ID)
			c.mu.Unlock()
			if ch != nil {
				r := reply{result: m.Result}
				if m.Error != nil {
					r.err = m.Error
				}
				ch <- r
			}
			continue
		}
		if m.Method != "" && c.events != nil {
			c.events(event{m.SessionID, m.Method, m.Params})
		}
	}
}

func (c *conn) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed, c.err = true, err
	for id, ch := range c.pending {
		ch <- reply{err: err}
		delete(c.pending, id)
	}
}

func (c *conn) write(ctx context.Context, id int64, session, method string, params any) error {
	if params == nil {
		params = struct{}{}
	}
	msg := map[string]any{"id": id, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return c.ws.Write(ctx, data)
}

// call sends one command and waits for its reply.
func (c *conn) call(ctx context.Context, session, method string, params, out any) error {
	return c.callAbort(ctx, nil, session, method, params, out)
}

// writeTimeout bounds one websocket write.
const writeTimeout = 10 * time.Second

// errAborted is a call whose abort channel closed before the reply came.
var errAborted = errors.New("call aborted")

// callAbort is call that also stops waiting when abort closes. Neither ctx
// nor abort cuts a write short: the websocket library closes the whole
// connection when a write's context ends mid-write, so a write runs under its
// own deadline and only the wait for the reply follows ctx and abort.
func (c *conn) callAbort(ctx context.Context, abort <-chan struct{}, session, method string, params, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := c.next.Add(1)
	ch := make(chan reply, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return c.err
	}
	c.pending[id] = ch
	c.mu.Unlock()
	forget := func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	err := c.write(wctx, id, session, method, params)
	cancel()
	if err != nil {
		forget()
		c.fail(ErrClosed)
		return ErrClosed
	}
	select {
	case r := <-ch:
		if r.err != nil {
			return fmt.Errorf("%s: %w", method, r.err)
		}
		if out != nil && len(r.result) > 0 {
			return json.Unmarshal(r.result, out)
		}
		return nil
	case <-ctx.Done():
		forget()
		return ctx.Err()
	case <-abort:
		forget()
		return errAborted
	}
}

// send fires a command without waiting; its reply is discarded. Safe from
// event handlers.
func (c *conn) send(session, method string, params any) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = c.write(ctx, c.next.Add(1), session, method, params)
}

func (c *conn) close() {
	_ = c.ws.Close()
	c.fail(ErrClosed)
}

func (c *conn) alive() bool {
	select {
	case <-c.done:
		return false
	default:
		c.mu.Lock()
		defer c.mu.Unlock()
		return !c.closed
	}
}
