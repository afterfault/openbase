// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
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
	// heard counts the messages from the browser (Chrome.responds).
	heard atomic.Int64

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

// readNul reads one NUL-terminated message into a newly owned slice.
func readNul(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	msg, borrowed, err := readNulInto(r, &buf)
	if err != nil {
		return nil, err
	}
	if borrowed {
		return bytes.Clone(msg), nil
	}
	return msg, nil
}

// maxScratchCap bounds the retained per-reader scratch buffer so a single
// large screenshot or AXTree does not pin megabytes forever.
const maxScratchCap = 2 << 20

// readNulInto reads one NUL-terminated message. When the entire message fits
// in r's internal buffer it returns a slice directly into r (borrowed=true,
// zero allocations); otherwise it appends into *scratch (borrowed=false).
// The returned slice is only valid until the next read on r.
func readNulInto(r *bufio.Reader, scratch *[]byte) ([]byte, bool, error) {
	part, err := r.ReadSlice(0)
	if err == nil {
		if len(part) > maxCDPMessage {
			return nil, false, errors.New("CDP message too large")
		}
		return part[:len(part)-1], true, nil
	}
	if !errors.Is(err, bufio.ErrBufferFull) {
		return nil, false, err
	}
	msg := (*scratch)[:0]
	if len(part) > maxCDPMessage {
		return nil, false, errors.New("CDP message too large")
	}
	msg = append(msg, part...)
	for {
		part, err = r.ReadSlice(0)
		if len(msg)+len(part) > maxCDPMessage {
			*scratch = nil
			return nil, false, errors.New("CDP message too large")
		}
		msg = append(msg, part...)
		if err == nil {
			*scratch = msg
			return msg[:len(msg)-1], false, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			*scratch = msg
			return nil, false, err
		}
	}
}

func (m *cdpMux) read(r io.Reader) {
	br := bufio.NewReaderSize(r, 256<<10)
	var scratch []byte
	for {
		msg, _, err := readNulInto(br, &scratch)
		if err != nil {
			break
		}
		m.heard.Add(1)
		m.dispatch(msg)
		if cap(scratch) > maxScratchCap {
			scratch = nil
		}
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
	b := frameCDPOut(msg)
	m.wmu.Lock()
	defer m.wmu.Unlock()
	_, err := m.w.Write(b)
	return err
}

// appendJSONString appends s as a valid JSON string literal, taking a fast
// zero-alloc path when s contains only printable non-escaped bytes.
func appendJSONString(b []byte, s string) []byte {
	for i := range len(s) {
		c := s[i]
		if c < 0x20 || c == '"' || c == '\\' {
			q, _ := json.Marshal(s)
			return append(b, q...)
		}
	}
	b = append(b, '"')
	b = append(b, s...)
	return append(b, '"')
}

// frameCDPOut serializes msg as a NUL-terminated JSON object in one allocation,
// copying msg.Params verbatim without re-parsing or reallocating for the NUL.
func frameCDPOut(msg cdpOut) []byte {
	n := 32 + len(msg.Method) + len(msg.SessionID) + len(msg.Params)
	b := make([]byte, 0, n)
	b = append(b, `{"id":`...)
	b = strconv.AppendInt(b, msg.ID, 10)
	if msg.SessionID != "" {
		b = append(b, `,"sessionId":`...)
		b = appendJSONString(b, msg.SessionID)
	}
	b = append(b, `,"method":`...)
	b = appendJSONString(b, msg.Method)
	if len(msg.Params) > 0 {
		b = append(b, `,"params":`...)
		b = append(b, msg.Params...)
	}
	b = append(b, '}', 0)
	return b
}

// frameToClient serializes msg as a NUL-terminated JSON object in one
// exact-sized allocation, copying raw JSON payloads verbatim.
func frameToClient(msg toClient) []byte {
	n := 48 + len(msg.ID) + len(msg.SessionID) + len(msg.Method) + len(msg.Params) + len(msg.Result) + len(msg.Error)
	b := make([]byte, 0, n)
	b = append(b, '{')
	comma := false
	putSep := func() {
		if comma {
			b = append(b, ',')
		}
		comma = true
	}
	if len(msg.ID) > 0 {
		putSep()
		b = append(b, `"id":`...)
		b = append(b, msg.ID...)
	}
	if msg.SessionID != "" {
		putSep()
		b = append(b, `"sessionId":`...)
		b = appendJSONString(b, msg.SessionID)
	}
	if msg.Method != "" {
		putSep()
		b = append(b, `"method":`...)
		b = appendJSONString(b, msg.Method)
	}
	if len(msg.Params) > 0 {
		putSep()
		b = append(b, `"params":`...)
		b = append(b, msg.Params...)
	}
	if len(msg.Result) > 0 {
		putSep()
		b = append(b, `"result":`...)
		b = append(b, msg.Result...)
	}
	if len(msg.Error) > 0 {
		putSep()
		b = append(b, `"error":`...)
		b = append(b, msg.Error...)
	}
	b = append(b, '}', 0)
	return b
}

// scanCDPEnvelope parses a top-level CDP JSON object without cloning large
// params/result/error payloads. Returns false if the input has escapes or
// structure requiring the fallback json.Unmarshal path.
func scanCDPEnvelope(raw []byte, out *cdpIn) bool {
	n := len(raw)
	i := 0
	for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
		i++
	}
	if i >= n || raw[i] != '{' {
		return false
	}
	i++
	first := true
	for {
		for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
			i++
		}
		if i >= n {
			return false
		}
		if raw[i] == '}' {
			if !first {
				return false
			}
			i++
			for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
				i++
			}
			return i == n
		}
		first = false
		if raw[i] != '"' {
			return false
		}
		kStart := i + 1
		i++
		for i < n && raw[i] != '"' {
			if raw[i] == '\\' {
				return false
			}
			i++
		}
		if i >= n {
			return false
		}
		key := raw[kStart:i]
		i++ // closing '"'
		for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
			i++
		}
		if i >= n || raw[i] != ':' {
			return false
		}
		i++
		for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
			i++
		}
		if i >= n {
			return false
		}
		vStart := i
		vEnd, ok := skipJSONValue(raw, i)
		if !ok {
			return false
		}
		val := raw[vStart:vEnd]
		switch string(key) {
		case "id":
			if len(val) == 0 || val[0] == '"' {
				return false
			}
			id, err := strconv.ParseInt(string(val), 10, 64)
			if err != nil {
				return false
			}
			out.ID = id
		case "sessionId":
			if len(val) < 2 || val[0] != '"' || bytes.IndexByte(val[1:len(val)-1], '\\') >= 0 {
				return false
			}
			out.SessionID = string(val[1 : len(val)-1])
		case "method":
			if len(val) < 2 || val[0] != '"' || bytes.IndexByte(val[1:len(val)-1], '\\') >= 0 {
				return false
			}
			out.Method = string(val[1 : len(val)-1])
		case "params":
			out.Params = val
		case "result":
			out.Result = val
		case "error":
			out.Error = val
		}
		i = vEnd
		for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
			i++
		}
		if i >= n {
			return false
		}
		if raw[i] == ',' {
			i++
			continue
		}
		if raw[i] == '}' {
			i++
			for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
				i++
			}
			return i == n
		}
		return false
	}
}

// skipJSONValue advances past one JSON value starting at raw[i] and returns
// its exclusive end index.
func skipJSONValue(raw []byte, i int) (int, bool) {
	n := len(raw)
	if i >= n {
		return 0, false
	}
	switch raw[i] {
	case '"':
		i++
		for i < n {
			q := bytes.IndexAny(raw[i:], `"\`)
			if q < 0 {
				return 0, false
			}
			i += q
			if raw[i] == '"' {
				return i + 1, true
			}
			i += 2
		}
		return 0, false
	case '{', '[':
		depth := 0
		for i < n {
			switch raw[i] {
			case '{', '[':
				depth++
				i++
			case '}', ']':
				depth--
				i++
				if depth == 0 {
					return i, true
				}
			case '"':
				end, ok := skipJSONString(raw, i)
				if !ok {
					return 0, false
				}
				i = end
			default:
				i++
			}
		}
		return 0, false
	default:
		start := i
		for i < n && raw[i] != ',' && raw[i] != '}' && raw[i] != ']' && raw[i] != ' ' && raw[i] != '\t' && raw[i] != '\n' && raw[i] != '\r' {
			i++
		}
		return i, i > start
	}
}

func skipJSONString(raw []byte, i int) (int, bool) {
	n := len(raw)
	i++ // skip opening '"'
	for i < n {
		q := bytes.IndexAny(raw[i:], `"\`)
		if q < 0 {
			return 0, false
		}
		i += q
		if raw[i] == '"' {
			return i + 1, true
		}
		i += 2
	}
	return 0, false
}

func (m *cdpMux) dispatch(raw []byte) {
	var in cdpIn
	if !scanCDPEnvelope(raw, &in) {
		in = cdpIn{}
		if json.Unmarshal(raw, &in) != nil {
			return
		}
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
			// Copy raw slices since raw may alias the reader buffer.
			in.Result = bytes.Clone(in.Result)
			in.Error = bytes.Clone(in.Error)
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
		if in.SessionID != c.root {
			// Pass-through: raw already has the exact sessionId, method and params.
			c.deliverRaw(raw)
			return
		}
		c.deliver(toClient{SessionID: "", Method: in.Method, Params: in.Params})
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
		f(in.SessionID, in.Method, bytes.Clone(in.Params))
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
	c.enqueue(frameToClient(msg))
}

func (c *cdpClient) deliverRaw(raw []byte) {
	b := make([]byte, len(raw)+1)
	copy(b, raw)
	b[len(raw)] = 0
	c.enqueue(b)
}

func (c *cdpClient) enqueue(b []byte) {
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
	m.pending[id] = pending{c: c, id: bytes.Clone(in.ID), method: in.Method}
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
		bw := bufio.NewWriterSize(w, 64<<10)
		for {
			select {
			case b := <-c.out:
				if _, err := bw.Write(b); err != nil {
					c.close()
					return
				}
				// Coalesce any immediately queued frames into one flush.
			drain:
				for range 64 {
					select {
					case b = <-c.out:
						if _, err := bw.Write(b); err != nil {
							c.close()
							return
						}
					default:
						break drain
					}
				}
				if err := bw.Flush(); err != nil {
					c.close()
					return
				}
			case <-c.gone:
				return
			}
		}
	}()
	var scratch []byte
	for {
		msg, _, err := readNulInto(r, &scratch)
		if err != nil {
			break
		}
		c.send(msg)
		if cap(scratch) > maxScratchCap {
			scratch = nil
		}
	}
	c.close()
}
