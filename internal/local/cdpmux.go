// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
)

// A browser the daemon starts has no debugging port: it speaks CDP over a
// pipe only the daemon holds (--remote-debugging-pipe), so no other process,
// and no other user on the machine, can connect to it. Clients reach it
// through the daemon's socket, which only the user can open. cdpMux shares
// the one pipe among them: each client gets a browser-level session of its
// own (Target.attachToBrowserTarget), which behaves as a connection of its
// own would (its own target discovery, auto-attach and browser contexts,
// disposed when it detaches), and sees only the replies and events of the
// sessions it attached.

// maxCDPMessage bounds one message on the pipe or from a client.
const maxCDPMessage = 256 << 20

// clientQueue is how many messages a client may fall behind by before it is
// cut off, so one slow client cannot stall the others. The safe-action
// interceptor is never cut off (attachGuard). A variable for tests.
var clientQueue = 8192

// cdpIn is a message from the browser.
type cdpIn struct {
	ID        int64           `json:"id,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     json.RawMessage `json:"error,omitempty"`
}

// cdpOut is a message to the browser.
type cdpOut struct {
	ID        int64           `json:"id"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params,omitempty"`
}

// toClient is a message to a client, with the client's own id.
type toClient struct {
	ID        json.RawMessage `json:"id,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     json.RawMessage `json:"error,omitempty"`
}

type pending struct {
	c      *cdpClient      // nil: the daemon's own call
	id     json.RawMessage // the client's id
	method string
	reply  chan cdpIn // the daemon's own call
}

type cdpMux struct {
	w    io.Writer
	wmu  sync.Mutex
	next atomic.Int64
	done chan struct{} // closed when the pipe from the browser ends

	mu       sync.Mutex
	pending  map[int64]pending
	sessions map[string]*cdpClient // every session a client attached, its root included
	closed   bool
	// own receives the events of the daemon's own connection and of
	// sessions no client attached. It must not block: the read loop calls it.
	own func(session, method string, params json.RawMessage)
}

// newCDPMux serves the pipe pair: w to the browser, r from it.
func newCDPMux(w io.Writer, r io.Reader) *cdpMux {
	m := &cdpMux{w: w, done: make(chan struct{}), pending: map[int64]pending{}, sessions: map[string]*cdpClient{}}
	go m.read(r)
	return m
}

// readNul reads one NUL-terminated message.
func readNul(r *bufio.Reader) ([]byte, error) {
	var msg []byte
	for {
		part, err := r.ReadSlice(0)
		if len(msg)+len(part) > maxCDPMessage {
			return nil, errors.New("CDP message too large")
		}
		msg = append(msg, part...)
		if err == nil {
			return msg[:len(msg)-1], nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}

func (m *cdpMux) read(r io.Reader) {
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		msg, err := readNul(br)
		if err != nil {
			break
		}
		m.dispatch(msg)
	}
	m.mu.Lock()
	m.closed = true
	clients := map[*cdpClient]bool{}
	for _, c := range m.sessions {
		clients[c] = true
	}
	for id, p := range m.pending {
		if p.reply != nil {
			close(p.reply)
		}
		delete(m.pending, id)
	}
	m.mu.Unlock()
	for c := range clients {
		c.close()
	}
	close(m.done)
}

func (m *cdpMux) write(msg cdpOut) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	m.wmu.Lock()
	defer m.wmu.Unlock()
	_, err = m.w.Write(append(b, 0))
	return err
}

func (m *cdpMux) dispatch(raw []byte) {
	var in cdpIn
	if json.Unmarshal(raw, &in) != nil {
		return
	}
	if in.ID != 0 {
		m.mu.Lock()
		p, ok := m.pending[in.ID]
		delete(m.pending, in.ID)
		if ok && p.c != nil && len(in.Error) == 0 && (p.method == "Target.attachToTarget" || p.method == "Target.attachToBrowserTarget") {
			var r struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(in.Result, &r) == nil && r.SessionID != "" && !p.c.isClosed() {
				m.sessions[r.SessionID] = p.c
			}
		}
		m.mu.Unlock()
		switch {
		case !ok:
		case p.reply != nil:
			p.reply <- in
		case p.c != nil:
			p.c.deliver(toClient{ID: p.id, SessionID: p.c.strip(in.SessionID), Result: in.Result, Error: in.Error})
		}
		return
	}
	if in.Method == "" {
		return
	}
	if in.SessionID == "" {
		m.ownEvent(in)
		return
	}
	var sub struct {
		SessionID string `json:"sessionId"`
	}
	m.mu.Lock()
	c := m.sessions[in.SessionID]
	switch in.Method {
	case "Target.attachedToTarget":
		if c != nil && json.Unmarshal(in.Params, &sub) == nil && sub.SessionID != "" {
			m.sessions[sub.SessionID] = c
		}
	case "Target.detachedFromTarget":
		if c != nil && json.Unmarshal(in.Params, &sub) == nil && m.sessions[sub.SessionID] == c && sub.SessionID != c.root {
			defer func() {
				m.mu.Lock()
				delete(m.sessions, sub.SessionID)
				m.mu.Unlock()
			}()
		}
	}
	m.mu.Unlock()
	if c != nil {
		c.deliver(toClient{SessionID: c.strip(in.SessionID), Method: in.Method, Params: in.Params})
		return
	}
	m.ownEvent(in)
}

// setOwn sets the handler of the daemon's own events.
func (m *cdpMux) setOwn(f func(session, method string, params json.RawMessage)) {
	m.mu.Lock()
	m.own = f
	m.mu.Unlock()
}

func (m *cdpMux) ownEvent(in cdpIn) {
	m.mu.Lock()
	f := m.own
	m.mu.Unlock()
	if f != nil {
		f(in.SessionID, in.Method, in.Params)
	}
}

// call sends a command on the daemon's own connection and waits for its
// result.
func (m *cdpMux) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	return m.callOn(ctx, "", method, params)
}

// callOn sends a command on session, one the daemon attached ("" is its
// own connection), and waits for its result.
func (m *cdpMux) callOn(ctx context.Context, session, method string, params any) (json.RawMessage, error) {
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	id := m.next.Add(1)
	ch := make(chan cdpIn, 1)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errors.New("the browser's debugging pipe is closed")
	}
	m.pending[id] = pending{method: method, reply: ch}
	m.mu.Unlock()
	if err := m.write(cdpOut{ID: id, SessionID: session, Method: method, Params: raw}); err != nil {
		m.forget(id)
		return nil, err
	}
	select {
	case in, ok := <-ch:
		if !ok {
			return nil, errors.New("the browser's debugging pipe is closed")
		}
		if len(in.Error) > 0 {
			return nil, errors.New(method + ": " + string(in.Error))
		}
		return in.Result, nil
	case <-ctx.Done():
		m.forget(id)
		return nil, ctx.Err()
	}
}

func (m *cdpMux) forget(id int64) {
	m.mu.Lock()
	delete(m.pending, id)
	m.mu.Unlock()
}

// attach makes a client: a browser-level session of its own. gate, when
// set, may refuse a client's command.
func (m *cdpMux) attach(ctx context.Context, gate func(method string) error) (*cdpClient, error) {
	return m.attachWith(ctx, gate, nil)
}

// attachGuard makes the client the safe-action interceptor uses. It is
// never cut off for falling behind: the browser waits for it instead. If
// it ends while the browser runs, lost is called before its session
// detaches, while Chromium still keeps the requests it paused: lost closes
// the browser, so none of them is sent.
func (m *cdpMux) attachGuard(ctx context.Context, lost func()) (*cdpClient, error) {
	if lost == nil {
		lost = func() {}
	}
	return m.attachWith(ctx, nil, lost)
}

func (m *cdpMux) attachWith(ctx context.Context, gate func(method string) error, lost func()) (*cdpClient, error) {
	res, err := m.call(ctx, "Target.attachToBrowserTarget", nil)
	if err != nil {
		return nil, err
	}
	var r struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(res, &r); err != nil || r.SessionID == "" {
		return nil, errors.New("the browser gave no session")
	}
	c := &cdpClient{m: m, root: r.SessionID, gate: gate, lost: lost, out: make(chan []byte, clientQueue), gone: make(chan struct{})}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errors.New("the browser's debugging pipe is closed")
	}
	m.sessions[c.root] = c
	m.mu.Unlock()
	return c, nil
}

// cdpClient is one client's view of the browser.
type cdpClient struct {
	m    *cdpMux
	root string
	gate func(method string) error
	out  chan []byte   // messages to the client
	gone chan struct{} // closed with the client
	once sync.Once
	// lost is set for the safe-action interceptor: it is never cut off,
	// and lost runs before its session detaches (attachGuard).
	lost func()
}

func (c *cdpClient) isClosed() bool {
	select {
	case <-c.gone:
		return true
	default:
		return false
	}
}

// strip hides the client's root session: to the client it is the
// connection itself.
func (c *cdpClient) strip(session string) string {
	if session == c.root {
		return ""
	}
	return session
}

func (c *cdpClient) deliver(msg toClient) {
	b, err := json.Marshal(msg)
	if err != nil {
		return
	}
	if c.lost != nil {
		// The interceptor is waited for: cutting it off would let
		// Chromium send what it holds.
		select {
		case <-c.gone:
		case c.out <- b:
		}
		return
	}
	select {
	case <-c.gone:
	case c.out <- b:
	default:
		c.close() // too far behind
	}
}

// send passes a client's message to the browser.
func (c *cdpClient) send(raw []byte) {
	var in struct {
		ID        json.RawMessage `json:"id"`
		SessionID string          `json:"sessionId"`
		Method    string          `json:"method"`
		Params    json.RawMessage `json:"params"`
	}
	if json.Unmarshal(raw, &in) != nil || len(in.ID) == 0 || in.Method == "" {
		return
	}
	fail := func(msg string) {
		e, _ := json.Marshal(map[string]any{"code": -32000, "message": msg})
		c.deliver(toClient{ID: in.ID, SessionID: in.SessionID, Error: e})
	}
	if c.gate != nil {
		if err := c.gate(in.Method); err != nil {
			fail(err.Error())
			return
		}
	}
	session := in.SessionID
	m := c.m
	id := m.next.Add(1)
	m.mu.Lock()
	if session == "" {
		session = c.root
	} else if m.sessions[session] != c {
		m.mu.Unlock()
		fail("No session with given id")
		return
	}
	if m.closed {
		m.mu.Unlock()
		fail("the browser's debugging pipe is closed")
		return
	}
	m.pending[id] = pending{c: c, id: in.ID, method: in.Method}
	m.mu.Unlock()
	if m.write(cdpOut{ID: id, SessionID: session, Method: in.Method, Params: in.Params}) != nil {
		m.forget(id)
		fail("the browser's debugging pipe is closed")
	}
}

// close ends the client: its root session detaches, and with it the browser
// contexts it made to go with its connection.
func (c *cdpClient) close() {
	c.once.Do(func() {
		close(c.gone)
		m := c.m
		m.mu.Lock()
		for s, owner := range m.sessions {
			if owner == c {
				delete(m.sessions, s)
			}
		}
		for id, p := range m.pending {
			if p.c == c {
				delete(m.pending, id)
			}
		}
		closed := m.closed
		m.mu.Unlock()
		if !closed && c.lost != nil {
			// The interceptor's session still holds requests: Chromium
			// sends them once it detaches, so the browser goes first.
			c.lost()
		}
		if !closed {
			params, _ := json.Marshal(map[string]string{"sessionId": c.root})
			_ = m.write(cdpOut{ID: m.next.Add(1), Method: "Target.detachFromTarget", Params: params})
		}
	})
}

// serve relays between the client and conn (NUL-terminated messages each
// way) until either ends.
func (c *cdpClient) serve(r *bufio.Reader, w io.Writer, closeConn func()) {
	go func() {
		defer closeConn()
		for {
			select {
			case b := <-c.out:
				if _, err := w.Write(append(b, 0)); err != nil {
					c.close()
					return
				}
			case <-c.gone:
				return
			}
		}
	}()
	for {
		msg, err := readNul(r)
		if err != nil {
			break
		}
		c.send(msg)
	}
	c.close()
}
