// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/resmap"
)

func mapPin(t *testing.T, mode string, urls ...string) *pinned {
	t.Helper()
	var es []resmap.SourceEntry
	for _, u := range urls {
		body := "<h1>served from map</h1>"
		es = append(es, resmap.SourceEntry{URL: u, BodyText: &body, ContentType: "text/html"})
	}
	m, err := resmap.FromManifest(resmap.SourceManifest{Entries: es}, nil, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return &pinned{mode: mode, events: &stream{kind: mapEventsKind, limit: 1 << 20}, match: resmap.NewMatcher(m, nil)}
}

// fetchAnswer waits for the interceptor's answer to request id on session S1.
func fetchAnswer(t *testing.T, f *fakeCDP, id string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		for _, c := range f.calls {
			if c.Session == "S1" && c.Params["requestId"] == id && strings.HasPrefix(c.Method, "Fetch.") {
				f.mu.Unlock()
				reason, _ := c.Params["errorReason"].(string)
				return strings.TrimSpace(c.Method + " " + reason)
			}
		}
		f.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no answer for %s", id)
	return ""
}

// waitViolations gives the interceptor time to report: it answers the
// request before it reports the violation, so a test that sees the answer
// can still be ahead of the report.
func waitViolations(s *sink, n int) []contract.NavigationViolation {
	deadline := time.Now().Add(5 * time.Second)
	for len(s.list()) < n && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	return s.list()
}

func attachPage(t *testing.T, f *fakeCDP) {
	t.Helper()
	f.wait("", "Target.setAutoAttach")
	f.send("", "Target.attachedToTarget", map[string]any{"sessionId": "S1", "targetInfo": map[string]any{"targetId": "T1", "type": "page"}, "waitingForDebugger": true})
	f.wait("S1", "Runtime.runIfWaitingForDebugger")
}

// The browser session itself intercepts, so the first document of
// Target.createTarget({url}) is paused before it reaches the network.
func TestMapInterceptsOnBrowserSession(t *testing.T) {
	f := newFakeCDP(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := applyInterception(ctx, f.url, nil, mapPin(t, resmap.ModeStrict, "https://a.test/"), nil, nil); err != nil {
		t.Fatal(err)
	}
	c := f.wait("", "Fetch.enable")
	if pats, _ := c.Params["patterns"].([]any); len(pats) == 0 {
		t.Fatalf("browser-level Fetch.enable without patterns: %+v", c.Params)
	}
}

// Domain-only navigation policies bind map answers too.
func TestMapAnswerDomainPolicy(t *testing.T) {
	for name, rules := range map[string]contract.NavigationRules{
		"blockedDomains": {BlockedDomains: []string{"evil.test"}},
		"allowedDomains": {AllowedDomains: []string{"good.test"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeCDP(t)
			s := &sink{}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := applyInterception(withNavHooks(ctx, navHooks{report: s.add}), f.url, policy(rules), mapPin(t, resmap.ModeStrict, "https://evil.test/login"), nil, nil); err != nil {
				t.Fatal(err)
			}
			attachPage(t, f)
			f.send("S1", "Fetch.requestPaused", map[string]any{"requestId": "r1", "request": map[string]any{"url": "https://evil.test/login", "method": "GET"}})
			if got := fetchAnswer(t, f, "r1"); got != "Fetch.failRequest BlockedByClient" {
				t.Errorf("a host the policy refuses was answered with %q", got)
			}
			if got := waitViolations(s, 1); len(got) != 1 {
				t.Errorf("violations %+v", got)
			}
		})
	}
}

// The egress proxy's floor (private ranges, the domain allowlist) applies to
// map answers: a map cannot mint a response the proxy would refuse.
func TestMapAnswerEgressFloor(t *testing.T) {
	e, _ := navEgress(t, &contract.Egress{AllowedDomains: []string{"a.test", "10.1.2.3"}})
	for raw, want := range map[string]string{
		"https://a.test/x":       "",
		"https://b.test/x":       contract.ViolationDomain,
		"http://10.1.2.3/admin":  contract.ViolationPrivateNetwork,
		"http://localhost:9222/": contract.ViolationDomain,
	} {
		kind, _, ok := e.mapFloor(raw)
		if ok != (want == "") || kind != want {
			t.Errorf("%s: got %q ok=%v, want %q", raw, kind, ok, want)
		}
	}
	open, _ := navEgress(t, &contract.Egress{})
	for _, raw := range []string{"http://127.0.0.1:9222/json", "http://localhost/", "http://192.168.1.1/", "http://[::1]/"} {
		if kind, _, ok := open.mapFloor(raw); ok || kind != contract.ViolationPrivateNetwork {
			t.Errorf("%s: kind %q ok=%v, want refused as private", raw, kind, ok)
		}
	}

	f := newFakeCDP(t)
	s := &sink{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pin := mapPin(t, resmap.ModeStrict, "http://192.168.1.1/router", "https://a.test/")
	pin.floor = open.mapFloor
	if err := applyInterception(withNavHooks(ctx, navHooks{report: s.add}), f.url, nil, pin, nil, nil); err != nil {
		t.Fatal(err)
	}
	attachPage(t, f)
	f.send("S1", "Fetch.requestPaused", map[string]any{"requestId": "r1", "request": map[string]any{"url": "http://192.168.1.1/router", "method": "GET"}})
	if got := fetchAnswer(t, f, "r1"); got != "Fetch.failRequest BlockedByClient" {
		t.Errorf("private host answered from the map: %q", got)
	}
	f.send("S1", "Fetch.requestPaused", map[string]any{"requestId": "r2", "request": map[string]any{"url": "https://a.test/", "method": "GET"}})
	if got := fetchAnswer(t, f, "r2"); got != "Fetch.fulfillRequest" {
		t.Errorf("public host: %q", got)
	}
	if v := s.list(); len(v) != 1 || v[0].Kind != contract.ViolationPrivateNetwork {
		t.Errorf("violations %+v", v)
	}
	if !strings.Contains(string(pin.events.take()), `"outcome":"blocked"`) {
		t.Error("no blocked map event")
	}
}

// streamCDP is a browser endpoint that serves response bodies through
// Fetch.takeResponseBodyAsStream and IO.read, in chunks of up to 1 MiB.
type streamCDP struct {
	t     *testing.T
	url   string
	body  []byte
	mu    sync.Mutex
	conn  *websocket.Conn
	calls []cdpCall
	ready chan struct{}
	read  int
	fail  map[string]bool // methods answered with an error
}

func newStreamCDP(t *testing.T, body []byte) *streamCDP {
	f := &streamCDP{t: t, body: body, ready: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.SetReadLimit(256 << 20) // fulfillRequest carries the whole body
		f.mu.Lock()
		f.conn = c
		f.mu.Unlock()
		close(f.ready)
		for {
			_, b, err := c.Read(context.Background())
			if err != nil {
				return
			}
			var m struct {
				ID        int
				SessionID string
				Method    string
				Params    map[string]any
			}
			_ = json.Unmarshal(b, &m)
			res := map[string]any{}
			f.mu.Lock()
			f.calls = append(f.calls, cdpCall{m.SessionID, m.Method, m.Params})
			switch m.Method {
			case "Fetch.takeResponseBodyAsStream":
				res["stream"] = "h1"
			case "IO.read":
				n := min(len(f.body)-f.read, 1<<20)
				res["data"], res["base64Encoded"], res["eof"] = base64.StdEncoding.EncodeToString(f.body[f.read:f.read+n]), true, f.read+n == len(f.body)
				f.read += n
			}
			reply := map[string]any{"id": m.ID, "result": res, "sessionId": m.SessionID}
			if f.fail[m.Method] {
				reply = map[string]any{"id": m.ID, "error": map[string]any{"message": "failed"}, "sessionId": m.SessionID}
			}
			f.mu.Unlock()
			out, _ := json.Marshal(reply)
			_ = c.Write(context.Background(), websocket.MessageText, out)
		}
	}))
	t.Cleanup(srv.Close)
	f.url = "ws" + strings.TrimPrefix(srv.URL, "http")
	return f
}

func (f *streamCDP) send(v any) {
	<-f.ready
	b, _ := json.Marshal(v)
	f.mu.Lock()
	c := f.conn
	f.mu.Unlock()
	_ = c.Write(context.Background(), websocket.MessageText, b)
}

func (f *streamCDP) answer(id string) (string, map[string]any) {
	f.t.Helper()
	// A 16 MiB body arrives in base64 JSON chunks; under -race on a shared
	// runner that takes well over 10 s.
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		for _, c := range f.calls {
			if c.Params["requestId"] == id && c.Method != "Fetch.takeResponseBodyAsStream" && strings.HasPrefix(c.Method, "Fetch.") {
				f.mu.Unlock()
				return c.Method, c.Params
			}
		}
		f.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatalf("no answer for %s", id)
	return "", nil
}

func (f *streamCDP) called(method string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c.Method == method {
			return true
		}
	}
	return false
}

func recordPin(budget int64) *pinned {
	p := &pinned{mode: resmap.ModeRecord, events: &stream{kind: mapEventsKind, limit: 1 << 20}, records: &stream{kind: mapCaptureKind, limit: 60 << 20},
		maxBody: resmap.MaxBodyBytes, reading: make(chan struct{}, 4)}
	p.budget.Store(budget)
	return p
}

func paused(id, u string, status int, headers ...string) map[string]any {
	h := []map[string]string{}
	for i := 0; i+1 < len(headers); i += 2 {
		h = append(h, map[string]string{"name": headers[i], "value": headers[i+1]})
	}
	return map[string]any{"method": "Fetch.requestPaused", "sessionId": "S1", "params": map[string]any{"requestId": id,
		"request": map[string]any{"url": u, "method": "GET"}, "responseStatusCode": status, "responseHeaders": h}}
}

func startRecord(t *testing.T, f *streamCDP, pin *pinned) chan error {
	t.Helper()
	lost := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := applyInterception(withNavHooks(ctx, navHooks{lost: func(err error) { lost <- err }}), f.url, nil, pin, nil, nil); err != nil {
		t.Fatal(err)
	}
	<-f.ready
	return lost
}

// A large chunked body (no Content-Length) is read in chunks: the
// connection survives, the request is answered, and a body over the cap
// fails that request only.
func TestRecordStreamsBodies(t *testing.T) {
	for name, size := range map[string]int{"fits": 5 << 20, "over cap": 50 << 20} {
		t.Run(name, func(t *testing.T) {
			f := newStreamCDP(t, make([]byte, size))
			pin := recordPin(64 << 20)
			lost := startRecord(t, f, pin)
			f.send(paused("r1", "https://a.test/blob", 200, "Content-Type", "application/octet-stream", "Content-Encoding", "gzip"))
			method, params := f.answer("r1")
			select {
			case err := <-lost:
				t.Fatalf("interceptor lost its connection: %v", err)
			case <-time.After(200 * time.Millisecond):
			}
			if size > resmap.MaxBodyBytes {
				if method != "Fetch.failRequest" || pin.recorded.Load() != 0 || pin.budget.Load() != 64<<20 {
					t.Errorf("over cap: %s, recorded %d, budget %d", method, pin.recorded.Load(), pin.budget.Load())
				}
				return
			}
			if method != "Fetch.fulfillRequest" {
				t.Fatalf("answered with %s", method)
			}
			for _, h := range params["responseHeaders"].([]any) {
				if strings.EqualFold(h.(map[string]any)["name"].(string), "content-encoding") {
					t.Error("decoded body handed back with Content-Encoding")
				}
			}
			// The body is stored after the page has it; under -race encoding
			// 5 MiB can take a while.
			for deadline := time.Now().Add(60 * time.Second); pin.recorded.Load()+pin.skipped.Load() == 0 && time.Now().Before(deadline); {
				time.Sleep(10 * time.Millisecond)
			}
			if pin.recorded.Load() != 1 || pin.budget.Load() != 64<<20-int64(size) {
				t.Errorf("recorded %d, budget %d", pin.recorded.Load(), pin.budget.Load())
			}
		})
	}
}

// A body refused for the budget costs nothing: later bodies that fit are
// still kept.
func TestRecordBudgetRefund(t *testing.T) {
	f := newStreamCDP(t, make([]byte, 3<<20))
	pin := recordPin(4 << 20)
	startRecord(t, f, pin)
	f.send(paused("r1", "https://a.test/a", 200))
	f.answer("r1")
	f.mu.Lock()
	f.read = 0
	f.mu.Unlock()
	f.send(paused("r2", "https://a.test/b", 200))
	f.answer("r2")
	deadline := time.Now().Add(5 * time.Second)
	for pin.recorded.Load()+pin.skipped.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if pin.recorded.Load() != 1 || pin.skipped.Load() != 1 || pin.budget.Load() != 1<<20 {
		t.Fatalf("recorded %d, skipped %d, budget %d", pin.recorded.Load(), pin.skipped.Load(), pin.budget.Load())
	}
	if !pin.reserve(512<<10) || pin.reserve(1<<20) {
		t.Error("reserve does not track what is left")
	}
}

// Server-sent events, media and the like are never read: they continue to
// the page as they arrive and are left out of the map.
func TestRecordSkipsStreams(t *testing.T) {
	f := newStreamCDP(t, []byte("data: x\n\n"))
	pin := recordPin(64 << 20)
	startRecord(t, f, pin)
	f.send(paused("r1", "https://a.test/events", 200, "Content-Type", "text/event-stream; charset=utf-8"))
	f.send(paused("r2", "https://a.test/file.zip", 200, "Content-Disposition", "attachment; filename=a.zip"))
	f.send(paused("r3", "https://a.test/img", 304))
	for _, id := range []string{"r1", "r2", "r3"} {
		if m, _ := f.answer(id); m != "Fetch.continueResponse" && m != "Fetch.continueRequest" {
			t.Errorf("%s answered with %s", id, m)
		}
	}
	if f.called("Fetch.takeResponseBodyAsStream") {
		t.Error("a streaming body was read")
	}
}

// Record mode drops cookies and Authorization unless the session keeps them.
func TestRecordDropsCredentials(t *testing.T) {
	h := []resmap.Header{{Name: "Set-Cookie", Value: "sid=1"}, {Name: "Content-Type", Value: "text/html"}, {Name: "WWW-Authenticate", Value: "Basic"}, {Name: "X-Api-Key", Value: "k"}}
	got := (&pinned{}).recordedHeaders(h)
	if len(got) != 2 || got[0].Name != "Content-Type" || got[1].Name != "WWW-Authenticate" {
		t.Errorf("kept %+v", got)
	}
	if got := (&pinned{keep: true}).recordedHeaders(h); len(got) != 4 {
		t.Errorf("keepCredentials dropped headers: %+v", got)
	}
}

// Strict mode turns the egress proxy offline: every connection outside the
// interceptor (preconnect, WebSocket, a developer tunnel) is refused and
// reported.
func TestEgressOffline(t *testing.T) {
	port := loopbackTarget(t)
	e, _ := navEgress(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}})
	var refused []string
	e.onOffline = func(addr string) { refused = append(refused, addr) }
	if c, err := e.open(context.Background(), "127.0.0.1:"+port); err != nil {
		t.Fatalf("online: %v", err)
	} else {
		_ = c.Close()
	}
	e.offline.Store(true)
	if _, err := e.open(context.Background(), "127.0.0.1:"+port); !errors.Is(err, errDenied) {
		t.Fatalf("offline: %v", err)
	}
	if len(refused) != 1 || refused[0] != "127.0.0.1:"+port {
		t.Errorf("refused %v", refused)
	}
}
