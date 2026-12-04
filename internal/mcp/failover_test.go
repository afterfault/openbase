// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeFallback stands in for this machine's browser.
type fakeFallback struct {
	mu    sync.Mutex
	calls []string // name and arguments of each call
	ended int
	panic string // a tool whose call panics
}

var fakeLocalTools = []string{"session_create", "navigate", "snapshot", "click", "scroll"}

func (f *fakeFallback) ready() error { return nil }

func (f *fakeFallback) tools() []*sdk.Tool {
	var out []*sdk.Tool
	for _, n := range fakeLocalTools {
		out = append(out, &sdk.Tool{Name: n, InputSchema: &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{"url": {Type: "string"}, "ref": {Type: "string"}, "dx": {Type: "number"}, "dy": {Type: "number"}}}})
	}
	return out
}

func (f *fakeFallback) serves(name string) bool {
	for _, n := range fakeLocalTools {
		if n == name {
			return true
		}
	}
	return false
}

func (f *fakeFallback) call(_ context.Context, _ *sdk.CallToolRequest, name string, args json.RawMessage) *sdk.CallToolResult {
	if name == f.panic {
		panic("boom in " + name)
	}
	f.mu.Lock()
	f.calls = append(f.calls, name+" "+string(args))
	f.mu.Unlock()
	return stamp(toolText(false, "local "+name), ModeLocal, localModeLine)
}

func (f *fakeFallback) end(context.Context) {
	f.mu.Lock()
	f.ended++
	f.mu.Unlock()
}

func (f *fakeFallback) close() {}

func (f *fakeFallback) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// fakeServer is an OpenBase server with a few tools, counting the calls
// each gets, that can drop a call's connection after reading it.
type fakeServer struct {
	life   sync.Mutex // guards hs
	hs     *httptest.Server
	addr   string
	mu     sync.Mutex
	counts map[string]int
	// slowList, when set, holds tools/list until it is closed.
	slowList chan struct{}
	// drop, when it returns "eof" or "reset" for a tool, ends the
	// connection that carried its call that way after the call ran.
	drop func(tool string) string
	// navigate answers navigate (nil: ok).
	navigate func() *sdk.CallToolResult
}

func (fs *fakeServer) count(tool string) int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.counts[tool]
}

func (fs *fakeServer) server() *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "remote", Version: "test"}, nil)
	obj := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{"url": {Type: "string"}, "ref": {Type: "string"}, "dx": {Type: "number"}, "dy": {Type: "number"}, "sessionId": {Type: "string"}}}
	for _, name := range []string{"session_create", "navigate", "snapshot", "click", "scroll", "sessions_list"} {
		t := &sdk.Tool{Name: name, InputSchema: obj}
		if name == "snapshot" || name == "sessions_list" {
			t.Annotations = &sdk.ToolAnnotations{ReadOnlyHint: true}
		}
		s.AddTool(t, func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			fs.mu.Lock()
			fs.counts[name]++
			nav := fs.navigate
			fs.mu.Unlock()
			if name == "navigate" && nav != nil {
				return nav(), nil
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "remote " + name + " " + string(req.Params.Arguments)}}}, nil
		})
	}
	return s
}

// handler serves MCP, dropping connections as drop says.
func (fs *fakeServer) handler() http.Handler {
	srv := fs.server()
	inner := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv }, nil)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || (fs.drop == nil && fs.slowList == nil) {
			inner.ServeHTTP(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var msg struct {
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.Unmarshal(body, &msg)
		if msg.Method == "tools/list" && fs.slowList != nil {
			select {
			case <-fs.slowList:
			case <-r.Context().Done():
				return
			}
		}
		how := ""
		if msg.Method == "tools/call" && fs.drop != nil {
			how = fs.drop(msg.Params.Name)
		}
		if how == "" {
			inner.ServeHTTP(w, r)
			return
		}
		// The call runs, then its connection ends without an answer.
		inner.ServeHTTP(httptest.NewRecorder(), r)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			panic(err)
		}
		if tc, ok := conn.(*net.TCPConn); ok && how == "reset" {
			_ = tc.SetLinger(0)
		}
		_ = conn.Close()
	})
}

func newFakeServer(t *testing.T, addr string) *fakeServer {
	t.Helper()
	fs := &fakeServer{counts: map[string]int{}}
	fs.start(t, addr)
	return fs
}

// start serves on addr ("" for any free port).
func (fs *fakeServer) start(t *testing.T, addr string) {
	t.Helper()
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	var ln net.Listener
	var err error
	for i := 0; i < 50; i++ {
		if ln, err = net.Listen("tcp", addr); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("listen on %s: %v", addr, err)
	}
	hs := httptest.NewUnstartedServer(fs.handler())
	hs.Listener = ln
	hs.Start()
	fs.life.Lock()
	fs.hs = hs
	fs.life.Unlock()
	fs.addr = ln.Addr().String()
	t.Cleanup(fs.stop)
}

// stop ends the server and every connection to it.
func (fs *fakeServer) stop() {
	fs.life.Lock()
	hs := fs.hs
	fs.hs = nil
	fs.life.Unlock()
	if hs == nil {
		return
	}
	hs.CloseClientConnections()
	hs.Close()
}

// fastFailover makes the waits short for a test.
func fastFailover(t *testing.T) {
	t.Helper()
	ow, of, os2, ob, orr := failoverWait, failoverFirstPause, switchBackWait, bridgeFirstWait, bridgeRetry
	failoverWait, failoverFirstPause, switchBackWait, bridgeFirstWait, bridgeRetry = 1500*time.Millisecond, 50*time.Millisecond, time.Second, 2*time.Second, 300*time.Millisecond
	t.Cleanup(func() {
		failoverWait, failoverFirstPause, switchBackWait, bridgeFirstWait, bridgeRetry = ow, of, os2, ob, orr
	})
}

func invoke(ctx context.Context, t *testing.T, cs *sdk.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	return contentText(res), res.IsError
}

// When the server stops answering, the bridge serves the next calls on this
// machine's browser under the same names, says so once, reopens the page the
// server session was on, and goes back to the server at a session_create
// once it answers.
func TestBridgeFailsOverAndBack(t *testing.T) {
	fastFailover(t)
	fs := newFakeServer(t, "")
	addr := fs.addr
	fb := &fakeFallback{}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + addr, APIKey: "k", fallback: fb})

	if text, isErr := invoke(ctx, t, cs, "navigate", map[string]any{"url": "https://a.example/"}); isErr || !strings.HasPrefix(text, "remote navigate") {
		t.Fatalf("navigate with the server up = %v %q", isErr, text)
	}
	fs.stop()

	start := time.Now()
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "snapshot", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	text, isErr := contentText(res), res.IsError
	// Clients join text blocks with nothing between them: the note is a
	// line of its own.
	var joined strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			joined.WriteString(tc.Text)
		}
	}
	if line := strings.SplitN(joined.String(), "\n", 2)[0]; !strings.Contains(line, "Switched") || strings.Contains(line, "local snapshot") {
		t.Errorf("the switch note does not stand on its own line: %q", joined.String())
	}
	if isErr || !strings.Contains(text, "Switched to this machine's browser") || !strings.Contains(text, "local snapshot") || !strings.Contains(text, "Reopened https://a.example/") {
		t.Fatalf("snapshot after the server stopped = %v %q", isErr, text)
	}
	if d := time.Since(start); d < failoverWait || d > failoverWait+5*time.Second {
		t.Errorf("failover took %s, want about %s", d, failoverWait)
	}
	if got := fb.seen(); len(got) != 2 || !strings.HasPrefix(got[0], "navigate") || !strings.HasPrefix(got[1], "snapshot") {
		t.Fatalf("local calls = %q, want the page reopened, then snapshot", got)
	}
	// Told once; the server's session id means nothing here.
	text, isErr = invoke(ctx, t, cs, "click", map[string]any{"ref": "e3", "sessionId": "0b0e8a52-2c43-4a2f-9a43-7d1e2f3c4b5a"})
	if isErr || strings.Contains(text, "Switched") || !strings.Contains(text, "local click") {
		t.Fatalf("click while failed over = %v %q", isErr, text)
	}
	if got := fb.seen(); !strings.Contains(got[2], `"ref":"e3"`) || strings.Contains(got[2], "sessionId") {
		t.Errorf("local click arguments = %s, want ref without sessionId", got[2])
	}

	// A session_create with the server still down stays here.
	if text, _ := invoke(ctx, t, cs, "session_create", nil); !strings.Contains(text, "local session_create") {
		t.Fatalf("session_create with the server down = %q", text)
	}
	fs.start(t, addr)
	text, isErr = invoke(ctx, t, cs, "session_create", nil)
	if isErr || !strings.Contains(text, "Back on the OpenBase server") || !strings.Contains(text, "remote session_create") {
		t.Fatalf("session_create once the server answers = %v %q", isErr, text)
	}
	fb.mu.Lock()
	ended := fb.ended
	fb.mu.Unlock()
	if ended != 1 {
		t.Errorf("local session ended %d times at the switch back, want 1", ended)
	}
	if text, _ := invoke(ctx, t, cs, "click", map[string]any{"ref": "e1"}); !strings.HasPrefix(text, "remote click") {
		t.Fatalf("click after the switch back = %q", text)
	}
}

// A call whose connection drops after it reached the server is sent again
// only when it only reads; a call that acts is never sent twice, and its
// outcome is reported as unknown. A call that never left this machine is
// sent once the server answers.
func TestBridgeResendsOnlyWhatIsSafe(t *testing.T) {
	for _, how := range []string{"eof", "reset"} {
		t.Run(how, func(t *testing.T) {
			fastFailover(t)
			fs := newFakeServer(t, "")
			var dropped sync.Map
			fs.drop = func(tool string) string {
				// Drop the first call of each tool.
				if _, again := dropped.LoadOrStore(tool, true); again {
					return ""
				}
				return how
			}
			fb := &fakeFallback{}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + fs.addr, APIKey: "k", fallback: fb})

			text, isErr := invoke(ctx, t, cs, "click", map[string]any{"ref": "e1"})
			if !isErr || !strings.Contains(text, "may or may not have run") {
				t.Fatalf("click whose connection dropped = %v %q", isErr, text)
			}
			if n := fs.count("click"); n != 1 {
				t.Fatalf("the server ran click %d times, want 1", n)
			}
			text, isErr = invoke(ctx, t, cs, "snapshot", nil)
			if isErr || !strings.HasPrefix(text, "remote snapshot") {
				t.Fatalf("snapshot whose connection dropped once = %v %q", isErr, text)
			}
			if n := fs.count("snapshot"); n != 2 {
				t.Errorf("the server ran snapshot %d times, want 2 (it reads only)", n)
			}
			if got := fb.seen(); len(got) != 0 {
				t.Errorf("served here while the server answered: %q", got)
			}
		})
	}
	t.Run("not sent", func(t *testing.T) {
		fastFailover(t)
		failoverWait = 5 * time.Second
		fs := newFakeServer(t, "")
		addr := fs.addr
		fb := &fakeFallback{}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + addr, APIKey: "k", fallback: fb})
		if _, isErr := invoke(ctx, t, cs, "snapshot", nil); isErr {
			t.Fatal("snapshot failed with the server up")
		}
		fs.stop()
		go func() {
			time.Sleep(time.Second)
			fs.start(t, addr)
		}()
		text, isErr := invoke(ctx, t, cs, "click", map[string]any{"ref": "e1"})
		if isErr || !strings.HasPrefix(text, "remote click") {
			t.Fatalf("click refused, then the server came back = %v %q", isErr, text)
		}
		if n := fs.count("click"); n != 1 {
			t.Errorf("the server ran click %d times, want 1", n)
		}
	})
}

// A call that acts, sent just before the server went away for good, is not
// run again on this machine either.
func TestBridgeFailoverDoesNotRepeatActions(t *testing.T) {
	fastFailover(t)
	fs := newFakeServer(t, "")
	fs.drop = func(tool string) string {
		if tool == "click" {
			go fs.stop()
			return "eof"
		}
		return ""
	}
	fb := &fakeFallback{}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + fs.addr, APIKey: "k", fallback: fb})
	text, isErr := invoke(ctx, t, cs, "click", map[string]any{"ref": "e1"})
	if !isErr || !strings.Contains(text, "may or may not have run") || !strings.Contains(text, "Switched to this machine's browser") {
		t.Fatalf("click as the server went away = %v %q", isErr, text)
	}
	if got := fb.seen(); len(got) != 0 {
		t.Fatalf("click ran here too: %q", got)
	}
	if text, _ := invoke(ctx, t, cs, "snapshot", nil); !strings.Contains(text, "local snapshot") {
		t.Fatalf("snapshot after the switch = %q", text)
	}
}

// With OPENBASE_FALLBACK=off (no fallback) the bridge reports the outage
// and serves nothing here.
func TestBridgeNoFallback(t *testing.T) {
	fastFailover(t)
	fs := newFakeServer(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + fs.addr, APIKey: "k"})
	if _, isErr := invoke(ctx, t, cs, "snapshot", nil); isErr {
		t.Fatal("snapshot failed with the server up")
	}
	fs.stop()
	text, isErr := invoke(ctx, t, cs, "snapshot", nil)
	if !isErr || !strings.Contains(text, "OpenBase server unreachable") || !strings.Contains(text, "OPENBASE_FALLBACK=off") {
		t.Fatalf("snapshot with the server down and no fallback = %v %q", isErr, text)
	}
}

// A bridge that starts while the server is down serves the page tools here
// at once, with openbase_status.
func TestBridgeStartsOnFallback(t *testing.T) {
	fastFailover(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	fb := &fakeFallback{}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + addr, APIKey: "k", fallback: fb})
	names := strings.Join(listNames(ctx, t, cs), " ")
	for _, want := range []string{"navigate", "snapshot", statusName} {
		if !strings.Contains(names, want) {
			t.Fatalf("tools with the server down = %s, want %s", names, want)
		}
	}
	text, isErr := invoke(ctx, t, cs, "navigate", map[string]any{"href": "https://a.example/"})
	if isErr || !strings.Contains(text, "Switched to this machine's browser") || !strings.Contains(text, "local navigate") {
		t.Fatalf("navigate with the server down at start = %v %q", isErr, text)
	}
	if got := fb.seen(); len(got) != 1 || !strings.Contains(got[0], `"url":"https://a.example/"`) {
		t.Errorf("local navigate arguments = %q, want href read as url", got)
	}
}

// A server that accepts the connection but does not list its tools (a
// loaded host) does not keep the bridge from answering: MCP clients give up
// after about 30 seconds. It serves here, and lists the server's tools once
// they come.
func TestBridgeStartsWhileServerHangs(t *testing.T) {
	fastFailover(t)
	fs := &fakeServer{counts: map[string]int{}, slowList: make(chan struct{})}
	fs.start(t, "")
	fb := &fakeFallback{}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	started := time.Now()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + fs.addr, APIKey: "k", fallback: fb})
	if d := time.Since(started); d > 3*bridgeFirstWait {
		t.Fatalf("bridge took %s to answer", d)
	}
	if text, isErr := invoke(ctx, t, cs, "snapshot", nil); isErr || !strings.Contains(text, "local snapshot") {
		t.Fatalf("snapshot while the server hangs = %v %q", isErr, text)
	}
	close(fs.slowList)
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(strings.Join(listNames(ctx, t, cs), " "), "sessions_list") {
		if time.Now().After(deadline) {
			t.Fatal("the server's tools were not listed once it answered")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// A navigate that fails because the home exit is unreachable runs on this
// machine's browser, which is on that exit's network.
func TestBridgeHomeExitFailover(t *testing.T) {
	fastFailover(t)
	fs := newFakeServer(t, "")
	fs.navigate = func() *sdk.CallToolResult {
		return toolText(true, "navigation to https://a.example/ failed: net::ERR_TUNNEL_CONNECTION_FAILED\nthis session's traffic leaves through home exit \"home\", which is unreachable (offline, or it refused the address).")
	}
	fb := &fakeFallback{}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + fs.addr, APIKey: "k", Exit: "home", fallback: fb})
	text, isErr := invoke(ctx, t, cs, "navigate", map[string]any{"url": "https://a.example/"})
	if isErr || !strings.Contains(text, `home exit "home" does not answer`) || !strings.Contains(text, "local navigate") {
		t.Fatalf("navigate with the home exit down = %v %q", isErr, text)
	}
	// Another exit's failure is the server's answer.
	fs2 := newFakeServer(t, "")
	fs2.navigate = fs.navigate
	cs2 := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + fs2.addr, APIKey: "k", Exit: "office", fallback: &fakeFallback{}})
	if text, isErr := invoke(ctx, t, cs2, "navigate", map[string]any{"url": "https://a.example/"}); !isErr || strings.Contains(text, "Switched") {
		t.Fatalf("navigate when another exit is down = %v %q", isErr, text)
	}
}

// A panic while serving a call becomes that call's error; the MCP server
// keeps serving.
func TestBridgeSurvivesPanic(t *testing.T) {
	fastFailover(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	fb := &fakeFallback{panic: "click"}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + addr, APIKey: "k", fallback: fb})
	text, isErr := invoke(ctx, t, cs, "click", map[string]any{"ref": "e1"})
	if !isErr || !strings.Contains(text, "internal error") || !strings.Contains(text, "boom in click") {
		t.Fatalf("click that panicked = %v %q", isErr, text)
	}
	if text, isErr := invoke(ctx, t, cs, "snapshot", nil); isErr || !strings.Contains(text, "local snapshot") {
		t.Fatalf("snapshot after a panic = %v %q", isErr, text)
	}
}

func TestRepeatable(t *testing.T) {
	ro := map[string]bool{"snapshot": true}
	for _, c := range []struct {
		name, args string
		want       bool
	}{
		{"snapshot", `{}`, true},
		{"click", `{"ref":"e1"}`, false},
		{"navigate", `{"url":"https://a.example/"}`, true},
		{"navigate", `{"url":"back"}`, false},
		{"navigate", `{"url":"reload"}`, false},
		{"tabs", `{"action":"list"}`, true},
		{"tabs", `{"action":"close","tab":"t1"}`, false},
		{"wait_for", `{"text":"x"}`, true},
		{"session_create", `{}`, false},
	} {
		if got := repeatable(ro, c.name, json.RawMessage(c.args)); got != c.want {
			t.Errorf("repeatable(%s %s) = %v, want %v", c.name, c.args, got, c.want)
		}
	}
}

func TestUnreachable(t *testing.T) {
	ctx := context.Background()
	gone, cancel := context.WithCancel(ctx)
	cancel()
	for _, c := range []struct {
		ctx  context.Context
		err  error
		want bool
	}{
		{ctx, syscall.ECONNREFUSED, true},
		{ctx, fmt.Errorf("calling tools/call: %w", io.EOF), true},
		{ctx, sdk.ErrConnectionClosed, true},
		{ctx, errors.New("connection reset by peer"), true},
		{ctx, errors.New("broken session: 401 Unauthorized"), false},
		{ctx, &jsonrpc.Error{Code: -32602, Message: "invalid params"}, false},
		{gone, io.EOF, false},
		{ctx, nil, false},
	} {
		if got := unreachable(c.ctx, c.err); got != c.want {
			t.Errorf("unreachable(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

func TestLocalAndServerArgs(t *testing.T) {
	if got := string(localArgs(json.RawMessage(`{"sessionId":"abc","ref":"e1"}`))); got != `{"ref":"e1"}` {
		t.Errorf("localArgs = %s", got)
	}
	if got := string(serverArgs(json.RawMessage(`{"sessionId":"local","where":"local","url":"u"}`))); got != `{"url":"u"}` {
		t.Errorf("serverArgs = %s", got)
	}
	in := `{"sessionId":"0b0e8a52","url":"u"}`
	if got := string(serverArgs(json.RawMessage(in))); got != in {
		t.Errorf("serverArgs changed a server session id: %s", got)
	}
}
