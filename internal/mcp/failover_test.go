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
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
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
	ow, of, os2, ob, orr, oca, ocw := failoverWait, failoverFirstPause, switchBackWait, bridgeFirstWait, bridgeRetry, callCheckAfter, callCheckWait
	failoverWait, failoverFirstPause, switchBackWait, bridgeFirstWait, bridgeRetry = 1500*time.Millisecond, 50*time.Millisecond, time.Second, 2*time.Second, 300*time.Millisecond
	callCheckAfter, callCheckWait = 300*time.Millisecond, 2*time.Second
	t.Cleanup(func() {
		failoverWait, failoverFirstPause, switchBackWait, bridgeFirstWait, bridgeRetry, callCheckAfter, callCheckWait = ow, of, os2, ob, orr, oca, ocw
	})
}

// testLookup resolves names for the fallback's address checks without
// DNS: lan.example is on the LAN, rebind.example answers a public and a
// private address, localhost is loopback, unresolved.example does not
// resolve, and every other name is public.
func testLookup(_ context.Context, host string) ([]netip.Addr, error) {
	switch host {
	case "localhost":
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	case "lan.example":
		return []netip.Addr{netip.MustParseAddr("192.168.1.20")}, nil
	case "rebind.example":
		return []netip.Addr{netip.MustParseAddr("93.184.215.14"), netip.MustParseAddr("10.0.0.5")}, nil
	case "unresolved.example":
		return nil, errors.New("no such host")
	}
	return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
}

// exitResult is the server's answer to a navigate its home exit did not
// carry, with the exit's state in the metadata ("" for a server that does
// not say).
func exitResult(url, exit, state string) *sdk.CallToolResult {
	res := toolText(true, "navigation to "+url+" failed: net::ERR_TUNNEL_CONNECTION_FAILED\nthis session's traffic leaves through home exit \""+exit+"\", which is unreachable (offline, or it refused the address).")
	if state != "" {
		res.Meta = sdk.Meta{exitStateMeta: map[string]any{"name": exit, "state": state}}
	}
	return res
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

// A navigate that fails because the home exit is offline runs on this
// machine's browser, which is on that exit's network.
func TestBridgeHomeExitFailover(t *testing.T) {
	fastFailover(t)
	fs := newFakeServer(t, "")
	fs.navigate = func() *sdk.CallToolResult { return exitResult("https://a.example/", "home", exitOffline) }
	fb := &fakeFallback{}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + fs.addr, APIKey: "k", Exit: "home", fallback: fb})
	text, isErr := invoke(ctx, t, cs, "navigate", map[string]any{"url": "https://a.example/"})
	if isErr || !strings.Contains(text, `home exit "home" is offline`) || !strings.Contains(text, "local navigate") {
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
		{"navigate", `{"url":"http://a.example/x?y=1"}`, true},
		{"navigate", `{"url":"about:blank"}`, true},
		// Code, or not the web: loading it again is not the same as once.
		{"navigate", `{"url":"javascript:document.forms[0].submit()"}`, false},
		{"navigate", `{"url":" JavaScript:alert(1)"}`, false},
		{"navigate", `{"url":"java\tscript:alert(1)"}`, false},
		{"navigate", `{"url":"javascript://a.example/%0aalert(1)"}`, false},
		{"navigate", `{"url":"data:text/html,<form>"}`, false},
		{"navigate", `{"url":"file:///etc/passwd"}`, false},
		{"navigate", `{"url":"a.example/x"}`, false},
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
		{ctx, &answered{status: 429, err: errors.New("Too Many Requests")}, false},
		{ctx, fmt.Errorf("connect: %w", &answered{status: 413, err: errors.New("x")}), false},
		{ctx, fmt.Errorf("%w (%w)", errStalled, context.Canceled), true},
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

// A home exit that is paused, or connected but refused the address (the
// LAN, metadata, a port it does not carry), refused on purpose: the bridge
// never loads that page here. A server that does not say the exit's state is
// never read as offline. When the exit is offline, this machine loads only
// what the exit would carry.
func TestBridgeHomeExitRefusalsStand(t *testing.T) {
	for _, c := range []struct{ name, state, url string }{
		{"paused", exitPaused, "https://a.example/"},
		{"paused LAN", exitPaused, "http://192.168.1.1/"},
		{"refused LAN", exitConnected, "http://192.168.1.1/"},
		{"refused public", exitConnected, "https://a.example/"},
		{"old server", "", "http://192.168.1.1/"},
		{"offline LAN", exitOffline, "http://192.168.1.1/"},
		{"offline metadata", exitOffline, "http://169.254.169.254/latest/meta-data/"},
		{"offline LAN name", exitOffline, "http://lan.example/"},
		{"offline rebinding name", exitOffline, "http://rebind.example/"},
		{"offline loopback", exitOffline, "http://localhost/"},
		{"offline IPv6 loopback", exitOffline, "http://[::1]/"},
		{"offline mapped IPv4", exitOffline, "http://[::ffff:192.168.1.1]/"},
		{"offline decimal IPv4", exitOffline, "http://3232235777/"},
		{"offline unresolved", exitOffline, "http://unresolved.example/"},
		{"offline port", exitOffline, "https://a.example:8443/"},
		{"offline javascript", exitOffline, "javascript:fetch('http://192.168.1.1/')"},
		{"offline file", exitOffline, "file:///etc/passwd"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fastFailover(t)
			fs := newFakeServer(t, "")
			fs.navigate = func() *sdk.CallToolResult { return exitResult(c.url, "home", c.state) }
			fb := &fakeFallback{}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + fs.addr, APIKey: "k", Exit: "home", fallback: fb})
			text, isErr := invoke(ctx, t, cs, "navigate", map[string]any{"url": c.url})
			if !isErr || strings.Contains(text, "Switched") {
				t.Fatalf("navigate %s with the exit %q = %v %q, want the server's error", c.url, c.state, isErr, text)
			}
			if got := fb.seen(); len(got) != 0 {
				t.Fatalf("loaded here though the exit refused it: %q", got)
			}
			// Later calls stay on the server.
			if text, _ := invoke(ctx, t, cs, "snapshot", nil); !strings.HasPrefix(text, "remote snapshot") {
				t.Fatalf("snapshot after the refusal = %q", text)
			}
			if c.state == exitOffline && !strings.Contains(text, "Not opened on this machine's browser instead") {
				t.Errorf("no reason given for not loading it here: %q", text)
			}
		})
	}
}

// After a switch because the home exit is offline, later navigates here are
// held to what the exit would carry.
func TestBridgeHomeExitFallbackKeepsExitRules(t *testing.T) {
	fastFailover(t)
	fs := newFakeServer(t, "")
	fs.navigate = func() *sdk.CallToolResult { return exitResult("https://a.example/", "home", exitOffline) }
	fb := &fakeFallback{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + fs.addr, APIKey: "k", Exit: "home", fallback: fb})
	if text, isErr := invoke(ctx, t, cs, "navigate", map[string]any{"url": "https://a.example/"}); isErr || !strings.Contains(text, "local navigate") {
		t.Fatalf("navigate with the exit offline = %v %q", isErr, text)
	}
	for _, u := range []string{"http://192.168.1.1/", "http://a.example:8080/", "http://localhost:3000/"} {
		text, isErr := invoke(ctx, t, cs, "navigate", map[string]any{"url": u})
		if !isErr || !strings.Contains(text, "Not opened on this machine's browser") {
			t.Errorf("navigate %s here = %v %q, want refused", u, isErr, text)
		}
	}
	if got := fb.seen(); len(got) != 1 {
		t.Errorf("local calls = %q, want only the first navigate", got)
	}
	if text, isErr := invoke(ctx, t, cs, "navigate", map[string]any{"url": "http://b.example/"}); isErr || !strings.Contains(text, "local navigate") {
		t.Errorf("navigate to a public page here = %v %q", isErr, text)
	}
}

// When the server is down, this machine's browser does not open private,
// LAN or loopback addresses for it either, except a port tunnel_open serves.
func TestBridgeFallbackRefusesPrivateAddresses(t *testing.T) {
	fastFailover(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	fb := &fakeFallback{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + addr, APIKey: "k", fallback: fb})
	for _, u := range []string{"http://192.168.1.1/", "http://10.1.2.3:8080/", "http://169.254.169.254/", "http://localhost:3000/", "http://lan.example/", "file:///etc/passwd"} {
		text, isErr := invoke(ctx, t, cs, "navigate", map[string]any{"url": u})
		if !isErr || !strings.Contains(text, "Not opened on this machine's browser") {
			t.Errorf("navigate %s with the server down = %v %q, want refused", u, isErr, text)
		}
	}
	if got := fb.seen(); len(got) != 0 {
		t.Fatalf("opened here: %q", got)
	}
	if text, isErr := invoke(ctx, t, cs, "navigate", map[string]any{"url": "https://a.example/"}); isErr || !strings.Contains(text, "local navigate") {
		t.Errorf("navigate to a public page with the server down = %v %q", isErr, text)
	}
}

func TestRefusedHere(t *testing.T) {
	br := newBridge(t.Context(), BridgeOptions{Exit: "home", lookup: testLookup})
	br.tunnels[3000] = &bridgeTunnel{}
	for _, c := range []struct {
		url   string
		exit  bool
		allow bool
	}{
		{"https://a.example/", false, true},
		{"a.example/path", false, true},
		{"http://a.example:8080/", false, true},
		{"http://a.example:8080/", true, false},
		{"back", true, true},
		{"about:blank", true, true},
		{"http://localhost:3000/", false, true}, // tunnel_open serves it
		{"http://localhost:3000/", true, false},
		{"http://localhost:3001/", false, false},
		{"http://127.0.0.2/", false, false},
		{"http://0.0.0.0/", false, false},
		{"http://[fe80::1]/", false, false},
		{"http://[fd00::1]/", false, false},
		{"http://100.64.0.1/", false, false},
		{"http://192.168.1.1/", false, false},
		{"http://rebind.example/", false, false},
		{"http://unresolved.example/", false, false},
		{"javascript:alert(1)", false, false},
		{"JAVASCRIPT://a.example/%0aalert(1)", false, false},
		{"data:text/html,x", false, false},
		{"view-source:http://192.168.1.1/", false, false},
		{"http://a.example:99999/", false, false},
		{"http://3232235777/", false, false},
		{"http://0xC0A80101/", false, false},
		{"http://192.168.1/", false, false},
		{"http://lan.example./", false, false},
		{"http://a.example./", false, true},
	} {
		why := br.refusedHere(t.Context(), c.url, c.exit)
		if (why == "") != c.allow {
			t.Errorf("refusedHere(%q, exit %v) = %q, want allowed %v", c.url, c.exit, why, c.allow)
		}
	}
}

// navigate to a javascript: URL runs code in the page: when its connection
// drops after the server got it, it is not sent again.
func TestBridgeJavascriptNavigateNotResent(t *testing.T) {
	fastFailover(t)
	fs := newFakeServer(t, "")
	var dropped atomic.Bool
	fs.drop = func(tool string) string {
		if tool == "navigate" && dropped.CompareAndSwap(false, true) {
			return "reset"
		}
		return ""
	}
	fb := &fakeFallback{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + fs.addr, APIKey: "k", fallback: fb})
	text, isErr := invoke(ctx, t, cs, "navigate", map[string]any{"url": "javascript:document.forms[0].submit()"})
	if n := fs.count("navigate"); n != 1 {
		t.Fatalf("the server ran navigate javascript: %d times after one reset, want 1", n)
	}
	if !isErr || !strings.Contains(text, "may or may not have run") {
		t.Errorf("result = %v %q, want the outcome reported as unknown", isErr, text)
	}
	if got := fb.seen(); len(got) != 0 {
		t.Errorf("ran here too: %q", got)
	}
	// It is not the page to reopen at a later switch.
	br := newBridge(ctx, BridgeOptions{})
	br.observe("navigate", json.RawMessage(`{"url":"javascript:alert(1)"}`), toolText(false, "ok"))
	if br.page != "" {
		t.Errorf("observe kept %q as the page to reopen", br.page)
	}
}

// statusServer is a fakeServer whose tools/call for tool answers with an
// HTTP status; hits counts those calls.
func statusServer(t *testing.T, tool string, code int, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	fs := &fakeServer{counts: map[string]int{}}
	inner := fs.handler()
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte(`"tools/call"`)) && bytes.Contains(body, []byte(`"`+tool+`"`)) {
				hits.Add(1)
				http.Error(w, http.StatusText(code), code)
				return
			}
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { hs.CloseClientConnections(); hs.Close() })
	return hs
}

// An HTTP status the server or its proxy answers with is an answer: the call
// is not sent again, the bridge stays on the server, and the agent sees the
// status. Only 502, 503 and 504 (nothing behind the gateway) are outages.
func TestBridgeHTTPStatusIsAnAnswer(t *testing.T) {
	for _, c := range []struct {
		tool string
		code int
	}{
		{"snapshot", http.StatusTooManyRequests},
		{"snapshot", http.StatusBadRequest},
		{"snapshot", http.StatusInternalServerError},
		{"snapshot", http.StatusRequestEntityTooLarge},
		{"click", http.StatusRequestEntityTooLarge},
		{"click", http.StatusTooManyRequests},
	} {
		t.Run(fmt.Sprintf("%s %d", c.tool, c.code), func(t *testing.T) {
			fastFailover(t)
			var hits atomic.Int32
			hs := statusServer(t, c.tool, c.code, &hits)
			fb := &fakeFallback{}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cs := startBridge(ctx, t, BridgeOptions{BaseURL: hs.URL, APIKey: "k", fallback: fb})
			text, isErr := invoke(ctx, t, cs, c.tool, map[string]any{"ref": "e1"})
			if n := hits.Load(); n != 1 {
				t.Errorf("the server got %s %d times, want 1", c.tool, n)
			}
			if !isErr || strings.Contains(text, "Switched") || strings.Contains(text, "may or may not have run") || !strings.Contains(text, fmt.Sprintf("HTTP %d", c.code)) {
				t.Fatalf("%s answered %d = %v %q, want the server's status", c.tool, c.code, isErr, text)
			}
			if c.code == http.StatusRequestEntityTooLarge && !strings.Contains(text, "too large") {
				t.Errorf("413 does not say the call is too large: %q", text)
			}
			if got := fb.seen(); len(got) != 0 {
				t.Errorf("served here: %q", got)
			}
		})
	}
	t.Run("503 is an outage", func(t *testing.T) {
		fastFailover(t)
		var hits atomic.Int32
		hs := statusServer(t, "snapshot", http.StatusServiceUnavailable, &hits)
		fb := &fakeFallback{}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cs := startBridge(ctx, t, BridgeOptions{BaseURL: hs.URL, APIKey: "k", fallback: fb})
		text, _ := invoke(ctx, t, cs, "snapshot", nil)
		if hits.Load() < 2 || !strings.Contains(text, "Switched") {
			t.Errorf("snapshot answered 503: hits %d, %q; want retried, then served here", hits.Load(), text)
		}
	})
}

// A server that stops answering everything while a call waits (a half-open
// connection, a dead forward, a wedged server) is failed over; a long call
// on a server that still answers pings keeps waiting.
func TestBridgeHungServerFailsOver(t *testing.T) {
	fastFailover(t)
	callCheckWait = 500 * time.Millisecond
	fs := &fakeServer{counts: map[string]int{}}
	inner := fs.handler()
	var hung atomic.Bool
	release := make(chan struct{})
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte(`"tools/call"`)) && bytes.Contains(body, []byte(`"snapshot"`)) {
				hung.Store(true)
			}
			if hung.Load() {
				select {
				case <-r.Context().Done():
				case <-release:
				}
				return
			}
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { close(release); hs.CloseClientConnections(); hs.Close() })
	fb := &fakeFallback{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: hs.URL, APIKey: "k", fallback: fb})
	start := time.Now()
	text, isErr := invoke(ctx, t, cs, "snapshot", nil)
	if isErr || !strings.Contains(text, "Switched") || !strings.Contains(text, "local snapshot") {
		t.Fatalf("snapshot on a hung server after %s = %v %q, want served here", time.Since(start), isErr, text)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Errorf("failover took %s", d)
	}
}

func TestBridgeSlowCallKeepsWaiting(t *testing.T) {
	fastFailover(t)
	fs := &fakeServer{counts: map[string]int{}}
	inner := fs.handler()
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte(`"tools/call"`)) && bytes.Contains(body, []byte(`"snapshot"`)) {
				time.Sleep(4 * callCheckAfter)
			}
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { hs.CloseClientConnections(); hs.Close() })
	fb := &fakeFallback{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: hs.URL, APIKey: "k", fallback: fb})
	if text, isErr := invoke(ctx, t, cs, "snapshot", nil); isErr || !strings.HasPrefix(text, "remote snapshot") {
		t.Fatalf("slow snapshot on a server that answers pings = %v %q", isErr, text)
	}
	if n := fs.count("snapshot"); n != 1 {
		t.Errorf("the server ran snapshot %d times, want 1", n)
	}
}

// A bridge that starts while the server is briefly down (the SSH forward
// comes up a second late) goes to the server once it answers, when nothing
// ran here yet.
func TestBridgeStartupBlipGoesBack(t *testing.T) {
	fastFailover(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	fb := &fakeFallback{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs := startBridge(ctx, t, BridgeOptions{BaseURL: "http://" + addr, APIKey: "k", fallback: fb})
	fs := newFakeServer(t, addr)
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(strings.Join(listNames(ctx, t, cs), " "), "sessions_list") {
		if time.Now().After(deadline) {
			t.Fatal("the server's tools were not listed once it answered")
		}
		time.Sleep(100 * time.Millisecond)
	}
	for i := 0; i < 2; i++ {
		if text, _ := invoke(ctx, t, cs, "navigate", map[string]any{"url": "https://a.example/"}); !strings.HasPrefix(text, "remote navigate") {
			t.Fatalf("navigate %d with the server back = %q", i, text)
		}
	}
	if n, got := fs.count("navigate"), fb.seen(); n != 2 || len(got) != 0 {
		t.Errorf("server navigates %d, local calls %q; want 2 and none", n, got)
	}
}
