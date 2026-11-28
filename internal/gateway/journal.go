// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// Charge raw JSON from the first captured byte through delivery to the sink.
// The queue limits both bytes and record count, including unanswered commands.
const captureBudget = 160 << 20

type logQueue struct {
	sink    contract.LogSink
	bytes   atomic.Int64
	dropped atomic.Uint64
	mu      sync.Mutex
	entries []contract.CDPLogEntry
	running bool
}

func (q *logQueue) release(e contract.CDPLogEntry) {
	q.bytes.Add(-int64(len(e.RequestRaw) + len(e.ResponseRaw)))
}

func (q *logQueue) push(e contract.CDPLogEntry) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.entries) >= 128 {
		q.dropped.Add(1)
		q.release(e)
		return
	}
	q.entries = append(q.entries, e)
	if !q.running {
		q.running = true
		go q.drain()
	}
}

func (q *logQueue) drain() {
	for {
		q.mu.Lock()
		if len(q.entries) == 0 {
			q.running = false
			q.mu.Unlock()
			return
		}
		entry := q.entries[0]
		q.entries[0] = contract.CDPLogEntry{}
		q.entries = q.entries[1:]
		q.mu.Unlock()
		q.sink.AppendCDP(entry)
		q.release(entry)
	}
}

type commandID struct {
	session string
	id      int64
}

type journal struct {
	session, target string
	queue           *logQueue
	in              chan *capture
	done            chan struct{}
	secrets         [][]byte
	cookies         *cookieValues
}

// One worker owns correlation for a connection. The sink drains independently.
// cookies holds the cookie values seen on the session's connections; nil keeps
// them for this connection only.
func newJournal(session, path string, queue *logQueue, secrets []string, cookies *cookieValues) *journal {
	target, _ := strings.CutPrefix(path, contract.AgentPathPageCDP)
	if path == contract.AgentPathBrowserCDP {
		target = ""
	}
	if cookies == nil {
		cookies = &cookieValues{}
	}
	j := &journal{session: session, target: target, queue: queue, in: make(chan *capture, 64), done: make(chan struct{}), cookies: cookies}
	for _, s := range secrets {
		if s != "" {
			j.secrets = append(j.secrets, []byte(s))
		}
	}
	go j.run()
	return j
}

type capture struct {
	j               *journal
	client, dropped bool
	at              time.Time
	data            []byte
}

func (j *journal) tap(client bool) func() wsrelay.Tap {
	return func() wsrelay.Tap { return &capture{j: j, client: client, at: time.Now().UTC()} }
}

func (m *capture) Write(p []byte) (int, error) {
	if !m.dropped {
		if m.j.queue.bytes.Add(int64(len(p))) > captureBudget {
			m.j.queue.bytes.Add(-int64(len(p)))
			m.Abort()
			m.j.queue.dropped.Add(1)
		} else {
			m.data = append(m.data, p...)
		}
	}
	return len(p), nil
}

func (m *capture) Abort() {
	m.j.queue.bytes.Add(-int64(len(m.data)))
	m.data = nil
	m.dropped = true
}

func (m *capture) Finish() {
	if m.dropped {
		return
	}
	select {
	case m.j.in <- m:
	default:
		m.Abort()
		m.j.queue.dropped.Add(1)
	}
}

func (j *journal) flush() { close(j.in); <-j.done }

// A field borrows its backing array from capture.data; the log entry owns it.
type field []byte

func (f *field) UnmarshalJSON(b []byte) error { *f = b; return nil }

type envelope struct {
	ID      *int64 `json:"id"`
	Session string `json:"sessionId"`
	Method  string `json:"method"`
	Params  field  `json:"params"`
	Result  field  `json:"result"`
}

func identifiers(e *contract.CDPLogEntry, b []byte) {
	var ids struct {
		Frame  string `json:"frameId"`
		Loader string `json:"loaderId"`
	}
	if json.Unmarshal(b, &ids) == nil {
		if ids.Frame != "" {
			e.FrameID = ids.Frame
		}
		if ids.Loader != "" {
			e.LoaderID = ids.Loader
		}
	}
}

// cookieMethods carry cookie values in their parameters or results. The CDP
// log keeps the method and timing of these commands but never the values.
var cookieMethods = map[string]bool{
	"Network.setCookie": true, "Network.setCookies": true, "Storage.setCookies": true,
	"Network.getCookies": true, "Network.getAllCookies": true, "Storage.getCookies": true,
}

// headerMethods carry HTTP headers, among them Cookie and Set-Cookie, in their
// parameters; those header values are not logged.
var headerMethods = map[string]bool{
	"Network.setExtraHTTPHeaders": true, "Fetch.continueRequest": true,
	"Fetch.fulfillRequest": true, "Fetch.continueResponse": true,
}

// wrappedMethods carry another CDP command, of any method, as a string; their
// parameters are never logged.
var wrappedMethods = map[string]bool{"Target.sendMessageToTarget": true}

var (
	redactedCookies = []byte(`{"redacted":"cookie values are not logged"}`)
	redactedValue   = []byte(`"[redacted]"`)
)

// cookieValues are the cookie values a session's clients wrote with, or read
// from, the cookie methods. A later command or reply that contains one has its
// parameters or result left out of the log. Values shorter than
// minCookieValue are not tracked: they would match unrelated text.
type cookieValues struct {
	mu   sync.Mutex
	vals [][]byte
}

const (
	minCookieValue  = 6
	maxCookieValues = 2048
)

func (v *cookieValues) add(s string) {
	if len(s) < minCookieValue {
		return
	}
	forms := [][]byte{[]byte(s)}
	if q, err := json.Marshal(s); err == nil && string(q[1:len(q)-1]) != s {
		// The value as it appears inside a JSON string.
		forms = append(forms, q[1:len(q)-1])
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, f := range forms {
		known := false
		for _, have := range v.vals {
			if bytes.Equal(have, f) {
				known = true
				break
			}
		}
		if known {
			continue
		}
		if len(v.vals) >= maxCookieValues {
			v.vals = v.vals[1:]
		}
		v.vals = append(v.vals, f)
	}
}

func (v *cookieValues) in(b []byte) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, have := range v.vals {
		if bytes.Contains(b, have) {
			return true
		}
	}
	return false
}

// learn records the cookie values in a cookie method's parameters or result:
// {"value": ...} (Network.setCookie) or {"cookies": [{"value": ...}]}.
func (v *cookieValues) learn(b []byte) {
	var one struct {
		Value   *string `json:"value"`
		Cookies []struct {
			Value string `json:"value"`
		} `json:"cookies"`
	}
	if json.Unmarshal(b, &one) != nil {
		return
	}
	if one.Value != nil {
		v.add(*one.Value)
	}
	for _, c := range one.Cookies {
		v.add(c.Value)
	}
}

func cookieHeader(name string) bool {
	return strings.EqualFold(name, "cookie") || strings.EqualFold(name, "set-cookie")
}

// redactHeaders replaces the values of Cookie and Set-Cookie headers in
// headers (an object) and responseHeaders (a list of name/value pairs), and
// binaryResponseHeaders, which cannot be inspected. It reports whether
// anything changed.
func redactHeaders(params []byte) ([]byte, bool) {
	var p map[string]json.RawMessage
	if json.Unmarshal(params, &p) != nil {
		return nil, false
	}
	changed := false
	for _, k := range []string{"headers", "responseHeaders"} {
		raw, ok := p[k]
		if !ok {
			continue
		}
		var obj map[string]json.RawMessage
		var list []map[string]json.RawMessage
		switch {
		case json.Unmarshal(raw, &obj) == nil:
			for name := range obj {
				if cookieHeader(name) {
					obj[name] = redactedValue
					changed = true
				}
			}
			p[k], _ = json.Marshal(obj)
		case json.Unmarshal(raw, &list) == nil:
			for _, h := range list {
				var name string
				if json.Unmarshal(h["name"], &name) != nil || cookieHeader(name) {
					h["value"] = redactedValue
					changed = true
				}
			}
			p[k], _ = json.Marshal(list)
		default:
			p[k] = redactedValue
			changed = true
		}
	}
	if _, ok := p["binaryResponseHeaders"]; ok {
		p["binaryResponseHeaders"] = redactedValue
		changed = true
	}
	if !changed {
		return nil, false
	}
	out, err := json.Marshal(p)
	if err != nil {
		return redactedCookies, true
	}
	return out, true
}

// redact replaces members of a raw CDP frame with the redaction marker and
// returns the new frame.
func (j *journal) redact(raw []byte, members ...string) []byte {
	return j.rewrite(raw, redactedCookies, members...)
}

// rewrite sets members of a raw CDP frame that are present to value and
// returns the new frame. It charges or refunds the size change to the queue's
// budget, which was charged for the original frame.
func (j *journal) rewrite(raw, value []byte, members ...string) []byte {
	var m map[string]json.RawMessage
	out := redactedCookies
	if json.Unmarshal(raw, &m) == nil {
		for _, member := range members {
			if _, ok := m[member]; ok {
				m[member] = value
			}
		}
		if b, err := json.Marshal(m); err == nil {
			out = b
		}
	}
	j.queue.bytes.Add(int64(len(out) - len(raw)))
	return out
}

func (j *journal) run() {
	defer close(j.done)
	pending := make(map[commandID]contract.CDPLogEntry)
	pages := make(map[string]int)
	for m := range j.in {
		var msg envelope
		secret := false
		for _, s := range j.secrets {
			if bytes.Contains(m.data, s) {
				secret = true
				break
			}
		}
		if secret || json.Unmarshal(m.data, &msg) != nil {
			m.Abort()
			continue
		}
		page := 0
		key := msg.Session
		if key == "" {
			key = j.target
		}
		if key != "" {
			page = pages[key]
			if page == 0 {
				if len(pages) >= 8192 {
					m.Abort()
					j.queue.dropped.Add(1)
					continue
				}
				page = len(pages) + 1
				pages[key] = page
			}
		}
		if msg.ID == nil {
			m.Abort()
			continue
		}
		id := commandID{msg.Session, *msg.ID}
		e, found := pending[id]
		if m.client && msg.Method != "" {
			if found {
				j.queue.push(e)
			} else if len(pending) >= 1024 {
				m.Abort()
				j.queue.dropped.Add(1)
				continue
			}
			e = contract.CDPLogEntry{SessionID: j.session, Method: msg.Method, PageID: page,
				RequestAt: m.at, RequestParams: msg.Params, RequestRaw: m.data}
			identifiers(&e, msg.Params)
			switch {
			case cookieMethods[msg.Method]:
				j.cookies.learn(msg.Params)
				e.RequestRaw, e.RequestParams = j.redact(m.data, "params"), redactedCookies
			case wrappedMethods[msg.Method]:
				e.RequestRaw, e.RequestParams = j.redact(m.data, "params"), redactedCookies
			case headerMethods[msg.Method]:
				if p, ok := redactHeaders(msg.Params); ok {
					e.RequestRaw, e.RequestParams = j.rewrite(m.data, p, "params"), p
				}
			}
			if j.cookies.in(e.RequestRaw) {
				e.RequestRaw, e.RequestParams = j.redact(e.RequestRaw, "params"), redactedCookies
			}
			pending[id] = e
		} else if !m.client && found {
			delete(pending, id)
			e.ResponseAt, e.ResponseRaw, e.ResponseResult = m.at, m.data, msg.Result
			identifiers(&e, msg.Result)
			if cookieMethods[e.Method] {
				j.cookies.learn(msg.Result)
			}
			if cookieMethods[e.Method] || j.cookies.in(m.data) {
				e.ResponseRaw = j.redact(m.data, "result", "error")
				e.ResponseResult = redactedCookies
			}
			j.queue.push(e)
		} else {
			m.Abort()
		}
	}
	for _, e := range pending {
		j.queue.push(e)
	}
}
