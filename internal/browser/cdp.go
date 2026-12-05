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

const (
	streamReadBuf      = 64 << 10
	streamWriteMaxKeep = 256 << 10
)

// streamTransport is CDP over a byte stream, each message ended by a NUL,
// as Chrome's --remote-debugging-pipe speaks it.
type streamTransport struct {
	c    net.Conn
	r    *bufio.Reader
	wmu  sync.Mutex
	wbuf []byte
}

func newStreamTransport(c net.Conn) *streamTransport {
	return &streamTransport{c: c, r: bufio.NewReaderSize(c, streamReadBuf)}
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
	t.wbuf = append(t.wbuf[:0], data...)
	t.wbuf = append(t.wbuf, 0)
	_, err := t.c.Write(t.wbuf)
	if cap(t.wbuf) > streamWriteMaxKeep {
		t.wbuf = nil
	}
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
			return newStreamTransport(c), nil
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

type cdpRequest struct {
	ID        int64  `json:"id"`
	SessionID string `json:"sessionId,omitempty"`
	Method    string `json:"method"`
	Params    any    `json:"params"`
}

func (c *conn) write(ctx context.Context, id int64, session, method string, params any) error {
	if params == nil {
		params = struct{}{}
	}
	data, err := json.Marshal(cdpRequest{
		ID:        id,
		SessionID: session,
		Method:    method,
		Params:    params,
	})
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

type pendingCall struct {
	c      *conn
	id     int64
	method string
	ch     chan reply
}

func (p *pendingCall) forget() {
	p.c.mu.Lock()
	delete(p.c.pending, p.id)
	p.c.mu.Unlock()
}

func (p *pendingCall) wait(ctx context.Context, abort <-chan struct{}, out any) error {
	select {
	case r := <-p.ch:
		if r.err != nil {
			return fmt.Errorf("%s: %w", p.method, r.err)
		}
		if out != nil && len(r.result) > 0 {
			return json.Unmarshal(r.result, out)
		}
		return nil
	case <-ctx.Done():
		p.forget()
		return ctx.Err()
	case <-abort:
		p.forget()
		return errAborted
	}
}

// start registers and writes a CDP command without waiting for its reply,
// allowing independent commands on a session to be pipelined in FIFO order.
// Callers must wait on or forget the returned pendingCall.
func (c *conn) start(ctx context.Context, session, method string, params any) (*pendingCall, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id := c.next.Add(1)
	ch := make(chan reply, 1)
	c.mu.Lock()
	if c.closed {
		err := c.err
		c.mu.Unlock()
		return nil, err
	}
	c.pending[id] = ch
	c.mu.Unlock()
	p := &pendingCall{c: c, id: id, method: method, ch: ch}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	err := c.write(wctx, id, session, method, params)
	cancel()
	if err != nil {
		p.forget()
		c.fail(ErrClosed)
		return nil, ErrClosed
	}
	return p, nil
}

// callAbort is call that also stops waiting when abort closes. Neither ctx
// nor abort cuts a write short: the websocket library closes the whole
// connection when a write's context ends mid-write, so a write runs under its
// own deadline and only the wait for the reply follows ctx and abort.
func (c *conn) callAbort(ctx context.Context, abort <-chan struct{}, session, method string, params, out any) error {
	p, err := c.start(ctx, session, method, params)
	if err != nil {
		return err
	}
	return p.wait(ctx, abort, out)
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
