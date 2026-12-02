// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/coder/websocket"
)

type fakeSession struct{ project, url, token string }

type fakeSessions struct {
	mu       sync.Mutex
	sessions map[string]fakeSession
}

func (f *fakeSessions) Agent(_ context.Context, projectID, sessionID string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[sessionID]
	if !ok || s.project != projectID {
		return "", "", contract.ErrNotFound
	}
	return s.url, s.token, nil
}

func (f *fakeSessions) AgentProject(_ context.Context, sessionID, token string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[sessionID]
	if !ok || s.token != token {
		return "", contract.ErrUnauthorized
	}
	return s.project, nil
}

// fakeAgent records the agent calls the registry makes.
type fakeAgent struct {
	mu     sync.Mutex
	calls  []string
	status int
}

func (a *fakeAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	a.mu.Lock()
	a.calls = append(a.calls, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization")+" "+string(body)))
	code := a.status
	a.mu.Unlock()
	if code == 0 {
		code = http.StatusNoContent
	}
	w.WriteHeader(code)
}

func (a *fakeAgent) log() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string{}, a.calls...)
}

type env struct {
	reg      *Registry
	pub      *httptest.Server
	internal *httptest.Server
	agent    *fakeAgent
	sessions *fakeSessions
}

var keys = map[string]string{"key-a": "proj-a", "key-a2": "proj-a", "key-b": "proj-b"}

func newEnv(t *testing.T, tune func(*Registry)) *env {
	t.Helper()
	e := &env{agent: &fakeAgent{}}
	agentSrv := httptest.NewServer(e.agent)
	e.sessions = &fakeSessions{sessions: map[string]fakeSession{
		"sess-a":  {"proj-a", agentSrv.URL, "agent-a"},
		"sess-a2": {"proj-a", agentSrv.URL, "agent-a2"},
		"sess-b":  {"proj-b", agentSrv.URL, "agent-b"},
	}}
	e.reg = NewRegistry(Options{Sessions: e.sessions, Authenticate: func(r *http.Request) (string, string, error) {
		key := r.Header.Get("X-BB-API-Key")
		if key == "" {
			key = bearer(r)
		}
		if p, ok := keys[key]; ok {
			return p, "id-" + key, nil
		}
		return "", "", contract.ErrUnauthorized
	}})
	if tune != nil {
		tune(e.reg)
	}
	e.pub = httptest.NewServer(e.reg.Public())
	e.internal = httptest.NewServer(e.reg.Internal())
	t.Cleanup(func() {
		e.reg.Close()
		e.pub.Close()
		e.internal.Close()
		agentSrv.Close()
	})
	return e
}

func wsURL(s string) string { return "ws" + strings.TrimPrefix(s, "http") }

// connect opens a control channel like the CLI does and returns the ready message.
func (e *env) connect(t *testing.T, key, query string) (*websocket.Conn, control) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL(e.pub.URL)+"/v1/x/tunnels/connect?"+query, //nolint:bodyclose // Dial owns the response body.
		&websocket.DialOptions{HTTPHeader: http.Header{"X-Bb-Api-Key": {key}}})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	m := readMsg(t, c, "ready")
	if m.TunnelID == "" {
		t.Fatal("ready without tunnel id")
	}
	return c, m
}

func readMsg(t *testing.T, c *websocket.Conn, kind string) control {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %s: %v", kind, err)
		}
		var m control
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		if m.Type == kind {
			return m
		}
	}
}

func (e *env) do(t *testing.T, method, path, key string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, e.pub.URL+path, nil)
	if key != "" {
		req.Header.Set("X-BB-API-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (e *env) agentDial(session, token, tunnelID string) (*websocket.Conn, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return dialStatus(ctx, wsURL(e.internal.URL)+"/internal/v1/sessions/"+session+"/tunnels/"+tunnelID,
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
}

func (e *env) streamDial(key, tunnelID string, stream uint64, token string) (*websocket.Conn, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return dialStatus(ctx, wsURL(e.pub.URL)+"/v1/x/tunnels/"+tunnelID+"/streams/"+strconv.FormatUint(stream, 10)+"?token="+token,
		&websocket.DialOptions{HTTPHeader: http.Header{"X-Bb-Api-Key": {key}}})
}

// dialStatus dials a WebSocket and returns the HTTP status of a refused handshake.
func dialStatus(ctx context.Context, target string, opts *websocket.DialOptions) (*websocket.Conn, int, error) {
	c, resp, err := websocket.Dial(ctx, target, opts) //nolint:bodyclose // Dial owns the response body.
	return c, statusOf(resp), err
}

func statusOf(resp *http.Response) int {
	if resp == nil {
		return 0
	}
	return resp.StatusCode
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestListAttachAndProjectIsolation(t *testing.T) {
	e := newEnv(t, nil)
	if code, body := e.do(t, "GET", "/v1/x/tunnels", ""); code != 401 || !strings.Contains(string(body), "\"statusCode\":401") {
		t.Fatalf("unauthenticated list: %d %s", code, body)
	}
	ctrl, ready := e.connect(t, "key-a", "port=3000")
	id := ready.TunnelID
	code, body := e.do(t, "GET", "/v1/x/tunnels", "key-a")
	var list []Info
	if err := json.Unmarshal(body, &list); code != 200 || err != nil || len(list) != 1 || list[0].Name != "localhost:3000" ||
		list[0].Port != 3000 || list[0].Attached == nil || len(list[0].Attached) != 0 {
		t.Fatalf("list: %d %s", code, body)
	}
	if code, body := e.do(t, "GET", "/v1/x/tunnels", "key-b"); code != 200 || strings.TrimSpace(string(body)) != "[]" {
		t.Fatalf("other project sees tunnels: %d %s", code, body)
	}
	// Another project cannot attach, close or attach into its own session.
	for _, path := range []string{"/v1/x/tunnels/" + id + "/sessions/sess-b", "/v1/x/tunnels/" + id + "/sessions/sess-a"} {
		if code, _ := e.do(t, "POST", path, "key-b"); code != 404 {
			t.Fatalf("cross-project attach %s: %d", path, code)
		}
	}
	if code, _ := e.do(t, "DELETE", "/v1/x/tunnels/"+id, "key-b"); code != 404 {
		t.Fatalf("cross-project delete: %d", code)
	}
	// The owner cannot attach into another project's session.
	if code, _ := e.do(t, "POST", "/v1/x/tunnels/"+id+"/sessions/sess-b", "key-a"); code != 404 {
		t.Fatalf("attach into foreign session: %d", code)
	}
	if len(e.agent.log()) != 0 {
		t.Fatalf("agent called for denied attaches: %v", e.agent.log())
	}
	code, body = e.do(t, "POST", "/v1/x/tunnels/"+id+"/sessions/sess-a", "key-a")
	var info Info
	if err := json.Unmarshal(body, &info); code != 200 || err != nil || len(info.Attached) != 1 || info.Attached[0] != "sess-a" {
		t.Fatalf("attach: %d %s", code, body)
	}
	if m := readMsg(t, ctrl, "attached"); m.SessionID != "sess-a" {
		t.Fatalf("attached event: %+v", m)
	}
	want := "PUT /v1/tunnels/3000 Bearer agent-a {\"tunnelId\":\"" + id + "\"}"
	if calls := e.agent.log(); len(calls) != 1 || calls[0] != want {
		t.Fatalf("agent calls %q, want %q", calls, want)
	}
	// A key from another project cannot open a stream of this tunnel.
	aw, _, err := e.agentDial("sess-a", "agent-a", id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = aw.CloseNow() }()
	open := readMsg(t, ctrl, "open")
	if c, code, err := e.streamDial("key-b", id, open.Stream, open.Token); err == nil || code != 404 {
		if c != nil {
			_ = c.CloseNow()
		}
		t.Fatalf("cross-project stream: %v %d", err, code)
	}
}

func TestAttachPortUnavailable(t *testing.T) {
	e := newEnv(t, nil)
	e.agent.status = http.StatusConflict
	_, ready := e.connect(t, "key-a", "port=3000")
	code, body := e.do(t, "POST", "/v1/x/tunnels/"+ready.TunnelID+"/sessions/sess-a", "key-a")
	if code != 409 || !strings.Contains(string(body), ErrPortUnavailable.Error()) {
		t.Fatalf("attach on busy port: %d %s", code, body)
	}
	if _, err := e.reg.Attach(context.Background(), "proj-a", "id-key-a", ready.TunnelID, "sess-a"); !errors.Is(err, ErrPortUnavailable) {
		t.Fatalf("Attach error %v", err)
	}
	if got := e.reg.List("proj-a", "id-key-a")[0].Attached; len(got) != 0 {
		t.Fatalf("failed attach recorded: %v", got)
	}
}

func TestConnectValidation(t *testing.T) {
	e := newEnv(t, nil)
	for _, q := range []string{"port=80", "port=9222", "port=9223", "port=70000", "port=x", "port=3000&sessionId=a/b", "port=3000&name=" + strings.Repeat("n", 200)} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		c, resp, err := websocket.Dial(ctx, wsURL(e.pub.URL)+"/v1/x/tunnels/connect?"+q, &websocket.DialOptions{HTTPHeader: http.Header{"X-Bb-Api-Key": {"key-a"}}}) //nolint:bodyclose // Dial owns the response body.
		code := statusOf(resp)
		cancel()
		if err == nil {
			_ = c.CloseNow()
		}
		if code != 400 {
			t.Errorf("%s: got %d", q, code)
		}
	}
}

func TestStreamRelayAndSingleUseToken(t *testing.T) {
	e := newEnv(t, nil)
	ctrl, ready := e.connect(t, "key-a", "port=3000&sessionId=sess-a&name=web")
	id := ready.TunnelID
	readMsg(t, ctrl, "attached")
	aw, _, err := e.agentDial("sess-a", "agent-a", id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = aw.CloseNow() }()
	open := readMsg(t, ctrl, "open")
	if _, code, err := e.streamDial("key-a", id, open.Stream, open.Token+"x"); err == nil || code != 401 {
		t.Fatalf("bad token: %v %d", err, code)
	}
	if _, code, err := e.streamDial("key-a", id, open.Stream+1, open.Token); err == nil || code != 404 {
		t.Fatalf("unknown stream: %v %d", err, code)
	}
	cw, _, err := e.streamDial("key-a", id, open.Stream, open.Token)
	if err != nil {
		t.Fatalf("good token refused: %v", err)
	}
	defer func() { _ = cw.CloseNow() }()
	if _, code, err := e.streamDial("key-a", id, open.Stream, open.Token); err == nil || code != 404 {
		t.Fatalf("token reused: %v %d", err, code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := aw.Write(ctx, websocket.MessageBinary, []byte("GET /")); err != nil {
		t.Fatal(err)
	}
	if _, b, err := cw.Read(ctx); err != nil || string(b) != "GET /" {
		t.Fatalf("to CLI: %q %v", b, err)
	}
	if err := cw.Write(ctx, websocket.MessageBinary, []byte("200 OK")); err != nil {
		t.Fatal(err)
	}
	if _, b, err := aw.Read(ctx); err != nil || string(b) != "200 OK" {
		t.Fatalf("to agent: %q %v", b, err)
	}
	// The CLI's normal close reaches the agent as a normal close.
	go func() { _ = cw.Close(websocket.StatusNormalClosure, "") }()
	if _, _, err := aw.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("agent side close: %v", err)
	}
	_ = aw.Close(websocket.StatusNormalClosure, "")
}

func TestAgentRouteAuthorization(t *testing.T) {
	e := newEnv(t, nil)
	_, ready := e.connect(t, "key-a", "port=3000&sessionId=sess-a")
	id := ready.TunnelID
	eventually(t, "attach", func() bool { return len(e.reg.List("proj-a", "id-key-a")[0].Attached) == 1 })
	for _, tc := range []struct {
		session, token, tunnel string
		want                   int
	}{
		{"sess-a", "wrong", id, 401},
		{"sess-a", "agent-b", id, 401},
		{"sess-b", "agent-b", id, 404},   // the tunnel belongs to another project
		{"sess-a2", "agent-a2", id, 404}, // same project, not attached there
		{"sess-a", "agent-a", "nope", 404},
	} {
		c, code, err := e.agentDial(tc.session, tc.token, tc.tunnel)
		if err == nil {
			_ = c.CloseNow()
		}
		if code != tc.want {
			t.Errorf("%+v: got %d", tc, code)
		}
	}
	req, _ := http.NewRequest("GET", e.internal.URL+"/internal/v1/sessions/sess-a/tunnels/"+id, nil)
	req.Header.Set("Authorization", "Bearer agent-a")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("plain GET: %d", resp.StatusCode)
	}
}

func TestRefusedAndPairingTimeout(t *testing.T) {
	e := newEnv(t, func(r *Registry) { r.pairTimeout = 300 * time.Millisecond })
	ctrl, ready := e.connect(t, "key-a", "port=3000&sessionId=sess-a")
	readMsg(t, ctrl, "attached")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// The CLI reports the local port refused: the agent side ends at once.
	aw, _, err := e.agentDial("sess-a", "agent-a", ready.TunnelID)
	if err != nil {
		t.Fatal(err)
	}
	open := readMsg(t, ctrl, "open")
	b, _ := json.Marshal(control{Type: "refused", Stream: open.Stream})
	start := time.Now()
	if err := ctrl.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
	if _, _, err := aw.Read(ctx); websocket.CloseStatus(err) != websocket.StatusTryAgainLater {
		t.Fatalf("refused stream: %v", err)
	}
	if time.Since(start) > 250*time.Millisecond {
		t.Fatalf("refused stream waited %s", time.Since(start))
	}

	// The CLI never answers: the pairing times out and the secret expires.
	// The timeout runs from the dial, so the clock starts before it: started
	// after reading the open message, a slow read made the wait look short.
	start = time.Now()
	aw, _, err = e.agentDial("sess-a", "agent-a", ready.TunnelID)
	if err != nil {
		t.Fatal(err)
	}
	open = readMsg(t, ctrl, "open")
	if _, _, err := aw.Read(ctx); websocket.CloseStatus(err) != websocket.StatusTryAgainLater {
		t.Fatalf("unpaired stream: %v", err)
	}
	if d := time.Since(start); d < 250*time.Millisecond || d > 3*time.Second {
		t.Fatalf("pairing timeout took %s", d)
	}
	if _, code, err := e.streamDial("key-a", ready.TunnelID, open.Stream, open.Token); err == nil || code != 404 {
		t.Fatalf("expired stream accepted: %v %d", err, code)
	}
}

func TestStreamCap(t *testing.T) {
	e := newEnv(t, func(r *Registry) { r.maxStreams = 2 })
	ctrl, ready := e.connect(t, "key-a", "port=3000&sessionId=sess-a")
	readMsg(t, ctrl, "attached")
	for range 2 {
		c, _, err := e.agentDial("sess-a", "agent-a", ready.TunnelID)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.CloseNow() }()
		readMsg(t, ctrl, "open")
	}
	if c, code, err := e.agentDial("sess-a", "agent-a", ready.TunnelID); err == nil || code != 503 {
		if c != nil {
			_ = c.CloseNow()
		}
		t.Fatalf("over the cap: %v %d", err, code)
	}
}

func TestCLIDisconnectEndsTunnel(t *testing.T) {
	e := newEnv(t, nil)
	ctrl, ready := e.connect(t, "key-a", "port=3000&sessionId=sess-a")
	id := ready.TunnelID
	readMsg(t, ctrl, "attached")
	aw, _, err := e.agentDial("sess-a", "agent-a", id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = aw.CloseNow() }()
	open := readMsg(t, ctrl, "open")
	cw, _, err := e.streamDial("key-a", id, open.Stream, open.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cw.CloseNow() }()
	_ = ctrl.CloseNow()
	eventually(t, "tunnel removal", func() bool { return len(e.reg.List("proj-a", "id-key-a")) == 0 })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, _, err := aw.Read(ctx); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("relayed stream survived the CLI: %v", err)
	}
	start := time.Now()
	if _, code, err := e.agentDial("sess-a", "agent-a", id); err == nil || code != 404 {
		t.Fatalf("browser connection after disconnect: %v %d", err, code)
	}
	if time.Since(start) > time.Second {
		t.Fatal("refusal was slow")
	}
	want := "DELETE /v1/tunnels/3000?tunnelId=" + id + " Bearer agent-a"
	eventually(t, "agent detach", func() bool {
		calls := e.agent.log()
		return len(calls) == 2 && calls[1] == want
	})
}

func TestSilentCLIDroppedByPing(t *testing.T) {
	e := newEnv(t, func(r *Registry) { r.pingInterval, r.pingTimeout = 50*time.Millisecond, 100*time.Millisecond })
	_, _ = e.connect(t, "key-a", "port=3000") // never read again, so pongs never come
	eventually(t, "silent CLI dropped", func() bool { return len(e.reg.List("proj-a", "id-key-a")) == 0 })
}

func TestCloseEndsEverything(t *testing.T) {
	e := newEnv(t, nil)
	ctrl, _ := e.connect(t, "key-a", "port=3000")
	e.reg.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, _, err := ctrl.Read(ctx); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("control survived Close: %v", err)
	}
	c, resp, err := websocket.Dial(ctx, wsURL(e.pub.URL)+"/v1/x/tunnels/connect?port=3000", &websocket.DialOptions{HTTPHeader: http.Header{"X-Bb-Api-Key": {"key-a"}}}) //nolint:bodyclose // Dial owns the response body.
	code := statusOf(resp)
	if err == nil {
		_ = c.CloseNow()
	}
	if code != 503 {
		t.Fatalf("connect after Close: %d", code)
	}
}

// syncBuffer collects the CLI's status lines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func startRun(t *testing.T, opts ClientOptions) (cancel func() error) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, opts) }()
	var once sync.Once
	var result error
	cancel = func() error {
		once.Do(func() {
			stop()
			select {
			case result = <-done:
			case <-time.After(5 * time.Second):
				result = errors.New("Run did not return")
			}
		})
		return result
	}
	t.Cleanup(func() { _ = cancel() })
	return cancel
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

// browse sends one HTTP request over a stream as the agent would and returns the raw response.
func (e *env) browse(t *testing.T, tunnelID string) (string, error) {
	t.Helper()
	aw, _, err := e.agentDial("sess-a", "agent-a", tunnelID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	nc := websocket.NetConn(ctx, aw, websocket.MessageBinary)
	defer func() { _ = nc.Close() }()
	if _, err := io.WriteString(nc, "GET / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
		return "", err
	}
	b, err := io.ReadAll(nc)
	return string(b), err
}

func TestRunServesStreamsAndRefusedPort(t *testing.T) {
	e := newEnv(t, nil)
	dev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "dev server says hi") }))
	defer dev.Close()
	port := dev.Listener.Addr().(*net.TCPAddr).Port
	out := &syncBuffer{}
	stop := startRun(t, ClientOptions{BaseURL: e.pub.URL + "/", APIKey: "key-a", Port: port, SessionID: "sess-a", Out: out})
	eventually(t, "attach", func() bool { l := e.reg.List("proj-a", "id-key-a"); return len(l) == 1 && len(l[0].Attached) == 1 })
	// The registry records the attachment before the client reads the reply
	// and prints its line, so wait for the line too.
	eventually(t, "attached line", func() bool { return strings.Contains(out.String(), "Attached to session sess-a") })
	id := e.reg.List("proj-a", "id-key-a")[0].ID
	got, err := e.browse(t, id)
	if err != nil || !strings.Contains(got, "200 OK") || !strings.HasSuffix(got, "dev server says hi") {
		t.Fatalf("browse: %q %v", got, err)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run after cancel: %v", err)
	}
	eventually(t, "tunnel removed", func() bool { return len(e.reg.List("proj-a", "id-key-a")) == 0 })
	if s := out.String(); !strings.Contains(s, "Tunnel "+id+" open") || !strings.Contains(s, "Attached to session sess-a") || strings.Contains(s, "key-a") {
		t.Fatalf("status lines: %q", s)
	}

	// Nothing listens on the local port: the browser side ends quickly, without waiting for the pairing timeout.
	closed := freePort(t)
	startRun(t, ClientOptions{BaseURL: e.pub.URL, APIKey: "key-a", Port: closed, SessionID: "sess-a"})
	eventually(t, "attach", func() bool { l := e.reg.List("proj-a", "id-key-a"); return len(l) == 1 && len(l[0].Attached) == 1 })
	start := time.Now()
	got, _ = e.browse(t, e.reg.List("proj-a", "id-key-a")[0].ID)
	if got != "" || time.Since(start) > 3*time.Second {
		t.Fatalf("refused port: %q after %s", got, time.Since(start))
	}
}

func TestRunReconnectsAndReattaches(t *testing.T) {
	minBackoff = 10 * time.Millisecond
	defer func() { minBackoff = 500 * time.Millisecond }()
	e := newEnv(t, nil)
	out := &syncBuffer{}
	startRun(t, ClientOptions{BaseURL: e.pub.URL, APIKey: "key-a", Port: 4000, SessionID: "sess-a", Out: out})
	eventually(t, "attach", func() bool { l := e.reg.List("proj-a", "id-key-a"); return len(l) == 1 && len(l[0].Attached) == 1 })
	first := e.reg.List("proj-a", "id-key-a")[0].ID
	e.reg.mu.Lock()
	tun := e.reg.tunnels[first]
	e.reg.mu.Unlock()
	tun.cancel() // the control channel drops, as on a network failure
	eventually(t, "reattach", func() bool {
		l := e.reg.List("proj-a", "id-key-a")
		return len(l) == 1 && l[0].ID != first && len(l[0].Attached) == 1 && l[0].Attached[0] == "sess-a"
	})
	if !strings.Contains(out.String(), "reconnecting") {
		t.Fatalf("status lines: %q", out.String())
	}
}

func TestRunStopsOnDeleteAndBadCredentials(t *testing.T) {
	e := newEnv(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := Run(ctx, ClientOptions{BaseURL: e.pub.URL, APIKey: "nope", Port: 3000}); err == nil || strings.Contains(err.Error(), "nope") {
		t.Fatalf("bad key: %v", err)
	}
	for _, o := range []ClientOptions{
		{BaseURL: "ftp://x", APIKey: "key-a", Port: 3000},
		{BaseURL: e.pub.URL, Port: 3000},
		{BaseURL: e.pub.URL, APIKey: "key-a", Port: 80},
		{BaseURL: e.pub.URL, APIKey: "key-a", Port: 9223},
	} {
		if err := Run(ctx, o); err == nil {
			t.Errorf("accepted %+v", o)
		}
	}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, ClientOptions{BaseURL: e.pub.URL, APIKey: "key-a", Port: 3000}) }()
	eventually(t, "tunnel", func() bool { return len(e.reg.List("proj-a", "id-key-a")) == 1 })
	if code, _ := e.do(t, "DELETE", "/v1/x/tunnels/"+e.reg.List("proj-a", "id-key-a")[0].ID, "key-a"); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "closed through the API") {
			t.Fatalf("Run after delete: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run kept going after the tunnel was deleted")
	}
	if len(e.reg.List("proj-a", "id-key-a")) != 0 {
		t.Fatal("deleted tunnel listed")
	}
}

func TestOnlyTheOpeningKeyAttachesUnlessShared(t *testing.T) {
	e := newEnv(t, nil)
	_, ready := e.connect(t, "key-a", "port=3000")
	private := ready.TunnelID
	code, body := e.do(t, "GET", "/v1/x/tunnels", "key-a2")
	var list []Info
	if err := json.Unmarshal(body, &list); code != 200 || err != nil || len(list) != 1 || list[0].Attachable || list[0].Shared {
		t.Fatalf("list for another key: %d %s", code, body)
	}
	code, body = e.do(t, "POST", "/v1/x/tunnels/"+private+"/sessions/sess-a", "key-a2")
	if code != 403 || !strings.Contains(string(body), "--share") {
		t.Fatalf("attach by another key of the project: %d %s", code, body)
	}
	if _, err := e.reg.Attach(t.Context(), "proj-a", "", private, "sess-a"); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("attach without a key ID: %v", err)
	}
	if len(e.agent.log()) != 0 {
		t.Fatalf("agent called for refused attaches: %v", e.agent.log())
	}
	if code, _ := e.do(t, "POST", "/v1/x/tunnels/"+private+"/sessions/sess-a", "key-a"); code != 200 {
		t.Fatalf("attach by the opening key: %d", code)
	}

	_, ready = e.connect(t, "key-a", "port=3001&share=1")
	shared := ready.TunnelID
	code, body = e.do(t, "POST", "/v1/x/tunnels/"+shared+"/sessions/sess-a2", "key-a2")
	var info Info
	if err := json.Unmarshal(body, &info); code != 200 || err != nil || !info.Shared {
		t.Fatalf("attach a shared tunnel by another key: %d %s", code, body)
	}
	if code, _ := e.do(t, "POST", "/v1/x/tunnels/"+shared+"/sessions/sess-b", "key-b"); code != 404 {
		t.Fatalf("another project attached a shared tunnel: %d", code)
	}
}

// TestReconnectReplacesOldTunnel: a CLI that reconnects names its previous
// tunnel, which goes away even when this side never saw the old channel
// fail, so tunnel_attach without an id is not left with two.
func TestReconnectReplacesOldTunnel(t *testing.T) {
	e := newEnv(t, nil)
	_, first := e.connect(t, "key-a", "port=3000")
	_, other := e.connect(t, "key-a2", "port=3000")
	_, second := e.connect(t, "key-a", "port=3000&replaces="+first.TunnelID)
	ids := func(key string) []string {
		var out []string
		for _, i := range e.reg.List("proj-a", "id-"+key) {
			out = append(out, i.ID)
		}
		return out
	}
	eventually(t, "old tunnel replaced", func() bool {
		got := ids("key-a")
		return len(got) == 2 && !slices.Contains(got, first.TunnelID) && slices.Contains(got, second.TunnelID)
	})
	// Another key cannot end someone else's tunnel this way.
	_, _ = e.connect(t, "key-a", "port=3001&replaces="+other.TunnelID)
	time.Sleep(100 * time.Millisecond)
	if !slices.Contains(ids("key-a"), other.TunnelID) {
		t.Fatal("a key replaced another key's tunnel")
	}
}

// TestClientExitDropsTunnel: the tunnel CLI closes its channel when it
// stops, and the tunnel leaves the list at once.
func TestClientExitDropsTunnel(t *testing.T) {
	e := newEnv(t, func(r *Registry) { r.pingInterval = time.Hour })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, ClientOptions{BaseURL: e.pub.URL, APIKey: "key-a", Port: 3000})
	}()
	eventually(t, "tunnel open", func() bool { return len(e.reg.List("proj-a", "id-key-a")) == 1 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	eventually(t, "tunnel dropped", func() bool { return len(e.reg.List("proj-a", "id-key-a")) == 0 })
}
