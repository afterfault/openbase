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
}

// One worker owns correlation for a connection. The sink drains independently.
func newJournal(session, path string, queue *logQueue, secrets []string) *journal {
	target, _ := strings.CutPrefix(path, contract.AgentPathPageCDP)
	if path == contract.AgentPathBrowserCDP {
		target = ""
	}
	j := &journal{session: session, target: target, queue: queue, in: make(chan *capture, 64), done: make(chan struct{})}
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

var redactedCookies = []byte(`{"redacted":"cookie values are not logged"}`)

// redact replaces one member of a raw CDP frame with the redaction marker and
// returns the new frame. It charges or refunds the size change to the queue's
// budget, which was charged for the original frame.
func (j *journal) redact(raw []byte, member string) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return redactedCookies
	}
	if _, ok := m[member]; ok {
		m[member] = redactedCookies
	}
	out, err := json.Marshal(m)
	if err != nil {
		out = redactedCookies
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
			if cookieMethods[msg.Method] {
				e.RequestRaw = j.redact(m.data, "params")
				e.RequestParams = redactedCookies
			}
			pending[id] = e
		} else if !m.client && found {
			delete(pending, id)
			e.ResponseAt, e.ResponseRaw, e.ResponseResult = m.at, m.data, msg.Result
			identifiers(&e, msg.Result)
			if cookieMethods[e.Method] {
				e.ResponseRaw = j.redact(m.data, "result")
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
