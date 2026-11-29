// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/tunnel"
	"github.com/coder/websocket"
)

// tunnelSessions is the control plane's session lookup for one session.
type tunnelSessions struct {
	mu       sync.Mutex
	agentURL string
}

func (s *tunnelSessions) Agent(_ context.Context, projectID, sessionID string) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if projectID != "proj" || sessionID != "sess-1" {
		return "", "", contract.ErrNotFound
	}
	return s.agentURL, "agent-token", nil
}

func (*tunnelSessions) AgentProject(_ context.Context, sessionID, token string) (string, error) {
	if sessionID != "sess-1" || token != "agent-token" {
		return "", contract.ErrUnauthorized
	}
	return "proj", nil
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// portPair returns the developer server's listener on 127.0.0.2 and a
// listener holding the same port on 127.0.0.1, where the agent listens once
// the tunnel attaches. A port picked free on 127.0.0.2 alone may be in use on
// 127.0.0.1 (another listener, or the source port of a loopback connection),
// and the attach then fails with "the session cannot listen on this port".
// The caller closes the 127.0.0.1 listener just before attaching.
func portPair(t *testing.T) (dev, reserved net.Listener) {
	t.Helper()
	for range 20 {
		hold, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := hold.Addr().(*net.TCPAddr).Port
		ln, err := net.Listen("tcp", "127.0.0.2:"+strconv.Itoa(port))
		if err == nil {
			return ln, hold
		}
		_ = hold.Close()
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Skipf("127.0.0.2 unavailable: %v", err)
		}
	}
	t.Fatal("no port free on both 127.0.0.1 and 127.0.0.2")
	return nil, nil
}

// statusLines collects the tunnel CLI's status lines.
type statusLines struct {
	mu    sync.Mutex
	lines []string
	added chan struct{}
}

func newStatusLines() *statusLines { return &statusLines{added: make(chan struct{}, 1)} }

func (s *statusLines) Write(p []byte) (int, error) {
	s.mu.Lock()
	s.lines = append(s.lines, strings.Split(strings.TrimRight(string(p), "\n"), "\n")...)
	s.mu.Unlock()
	select {
	case s.added <- struct{}{}:
	default:
	}
	return len(p), nil
}

// waitFor returns the first line that starts with one of prefixes.
func (s *statusLines) waitFor(t *testing.T, wait time.Duration, prefixes ...string) string {
	t.Helper()
	deadline := time.After(wait)
	for {
		s.mu.Lock()
		for _, l := range s.lines {
			for _, p := range prefixes {
				if strings.HasPrefix(l, p) {
					s.mu.Unlock()
					return l
				}
			}
		}
		seen := append([]string(nil), s.lines...)
		s.mu.Unlock()
		select {
		case <-s.added:
		case <-deadline:
			t.Fatalf("no %q line from the tunnel CLI after %s; it printed %q", prefixes, wait, seen)
		}
	}
}

// directClient is Chromium without the egress proxy.
var directClient = &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 10 * time.Second}

func get(c *http.Client, target string) (string, error) {
	resp, err := c.Get(target)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return string(b), &url.Error{Op: "GET", URL: target, Err: io.ErrUnexpectedEOF}
	}
	return string(b), err
}

// TestTunnelEndToEnd runs the CLI, the registry and the agent's real loopback
// listener in one process: a request to the session's 127.0.0.1:<port> reaches
// the developer's server, which listens on 127.0.0.2 so both can use the port.
func TestTunnelEndToEnd(t *testing.T) {
	devLn, reserved := portPair(t)
	port := devLn.Addr().(*net.TCPAddr).Port
	big := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "hello from "+r.Host) })
	mux.HandleFunc("/big", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(big) })
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.SetReadLimit(1 << 20)
		defer func() { _ = c.CloseNow() }()
		for {
			kind, b, err := c.Read(r.Context())
			if err != nil || c.Write(r.Context(), kind, b) != nil {
				return
			}
		}
	})
	dev := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = dev.Serve(devLn) }()
	defer func() { _ = dev.Close() }()

	sessions := &tunnelSessions{}
	reg := tunnel.NewRegistry(tunnel.Options{Sessions: sessions, Authenticate: func(r *http.Request) (string, string, error) {
		if r.Header.Get("X-BB-API-Key") == "dev-key" {
			return "proj", "dev", nil
		}
		return "", "", contract.ErrUnauthorized
	}})
	defer reg.Close()
	internal := httptest.NewServer(reg.Internal())
	defer internal.Close()
	pub := httptest.NewServer(reg.Public())
	defer pub.Close()

	control, _ := url.Parse(internal.URL)
	tun := newTunnels(context.Background(), config.Agent{ID: "sess-1", Token: "agent-token", Control: control}, slog.New(slog.DiscardHandler))
	defer tun.close()
	agentSrv := httptest.NewServer(&api{id: "sess-1", auth: sha256.Sum256([]byte("Bearer agent-token")), state: &state{tunnels: tun}})
	defer agentSrv.Close()
	sessions.mu.Lock()
	sessions.agentURL = agentSrv.URL
	sessions.mu.Unlock()

	runCtx, stopRun := context.WithCancel(context.Background())
	defer stopRun()
	runDone := make(chan error, 1)
	out := newStatusLines()
	// The agent listens on 127.0.0.1:port once the tunnel attaches.
	_ = reserved.Close()
	go func() {
		runDone <- tunnel.Run(runCtx, tunnel.ClientOptions{BaseURL: pub.URL, APIKey: "dev-key", Port: port, Host: "127.0.0.2", SessionID: "sess-1", Out: out})
	}()
	// The control plane tells the CLI how the attach ended; wait for that
	// line rather than polling against a fixed deadline, so a slow attach
	// (-race on a busy host) still passes and a failed one says why.
	if line := out.waitFor(t, 60*time.Second, "Attached to session", "Could not attach"); !strings.HasPrefix(line, "Attached") {
		t.Fatalf("attach: %s", line)
	}
	if l := reg.List("proj", "dev"); len(l) != 1 || len(l[0].Attached) != 1 || !tun.active(port) {
		t.Fatalf("attached, but the registry lists %+v and the agent listens: %v", l, tun.active(port))
	}
	base := "http://127.0.0.1:" + strconv.Itoa(port)

	if body, err := get(directClient, base+"/"); err != nil || body != "hello from 127.0.0.1:"+strconv.Itoa(port) {
		t.Fatalf("GET /: %q %v", body, err)
	}
	if body, err := get(directClient, base+"/big"); err != nil || body != string(big) {
		t.Fatalf("GET /big: %d bytes, %v", len(body), err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for range 20 {
		wg.Go(func() {
			c := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, Timeout: 10 * time.Second}
			if _, err := get(c, base+"/"); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent GET: %v", err)
	}

	// A WebSocket (HMR) works through the tunnel.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws://127.0.0.1:"+strconv.Itoa(port)+"/ws", &websocket.DialOptions{HTTPClient: directClient}) //nolint:bodyclose // Dial owns the response body.
	if err != nil {
		t.Fatalf("WebSocket through the tunnel: %v", err)
	}
	ws.SetReadLimit(1 << 20)
	for _, msg := range []string{"hmr:update", strings.Repeat("x", 100<<10)} {
		if err := ws.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			t.Fatal(err)
		}
		if _, b, err := ws.Read(ctx); err != nil || string(b) != msg {
			t.Fatalf("echo: %d bytes, %v", len(b), err)
		}
	}
	_ = ws.Close(websocket.StatusNormalClosure, "")

	// With egress on, Chromium sends localhost to the proxy, which allows the tunnel's port.
	e, err := newEgress(&contract.Egress{AllowedDomains: []string{"example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	e.loopback = tun.active
	if body, err := get(proxyClient(t, e), "http://localhost:"+strconv.Itoa(port)+"/"); err != nil || body != "hello from localhost:"+strconv.Itoa(port) {
		t.Fatalf("GET through egress: %q %v", body, err)
	}

	// The CLI goes away: the tunnel is removed, the agent stops listening and
	// browser connections fail at once.
	stopRun()
	if err := <-runDone; err != nil {
		t.Fatalf("Run: %v", err)
	}
	waitUntil(t, "detach", func() bool { return len(reg.List("proj", "dev")) == 0 && !tun.active(port) })
	start := time.Now()
	if _, err := get(directClient, base+"/"); err == nil {
		t.Fatal("request succeeded after the CLI left")
	}
	// A listener whose tunnel is gone resets connections instead of hanging.
	// The port was free for a moment after the detach, so another process may
	// hold it now: any free port shows the same.
	stale := port
	for tries := 0; ; tries++ {
		err := tun.listen(stale, "gone")
		if err == nil {
			break
		}
		if !errors.Is(err, errTunnelInUse) || tries == 20 {
			t.Fatal(err)
		}
		_, held := portPair(t)
		stale = held.Addr().(*net.TCPAddr).Port
		_ = held.Close()
	}
	if _, err := get(directClient, "http://127.0.0.1:"+strconv.Itoa(stale)+"/"); err == nil {
		t.Fatal("request through a stale listener succeeded")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("failures took %s", d)
	}
}

func TestTunnelAgentEndpoint(t *testing.T) {
	control, _ := url.Parse("http://127.0.0.1:1") // nothing listens: carried connections are reset
	tun := newTunnels(context.Background(), config.Agent{ID: "s", Token: "tok", Control: control}, slog.New(slog.DiscardHandler))
	srv := httptest.NewServer(&api{id: "s", auth: sha256.Sum256([]byte("Bearer tok")), state: &state{tunnels: tun}})
	defer srv.Close()
	call := func(method, path, body, token string) int {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	busyPort := strconv.Itoa(busy.Addr().(*net.TCPAddr).Port)
	freeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free := freeLn.Addr().(*net.TCPAddr).Port
	_ = freeLn.Close()
	freePath := contract.AgentPathTunnels + strconv.Itoa(free)
	ok := `{"tunnelId":"t1"}`
	for _, tc := range []struct {
		method, path, body, token string
		want                      int
	}{
		{"PUT", freePath, ok, "wrong", 401},
		{"PUT", contract.AgentPathTunnels + "abc", ok, "tok", 400},
		{"PUT", contract.AgentPathTunnels + "0", ok, "tok", 400},
		{"PUT", contract.AgentPathTunnels + "03000", ok, "tok", 400},
		{"PUT", contract.AgentPathTunnels + "70000", ok, "tok", 400},
		{"PUT", contract.AgentPathTunnels + "80", ok, "tok", 409},
		{"PUT", contract.AgentPathTunnels + "9222", ok, "tok", 409},
		{"PUT", contract.AgentPathTunnels + "9223", ok, "tok", 409},
		{"PUT", contract.AgentPathTunnels + busyPort, ok, "tok", 409},
		{"PUT", freePath, "{}", "tok", 400},
		{"PUT", freePath, `{"tunnelId":"a/b"}`, "tok", 400},
		{"POST", freePath, ok, "tok", 405},
	} {
		if got := call(tc.method, tc.path, tc.body, tc.token); got != tc.want {
			t.Errorf("%s %s %s: got %d, want %d", tc.method, tc.path, tc.body, got, tc.want)
		}
	}
	if tun.active(free) {
		t.Fatal("rejected PUT left a listener")
	}
	if got := call("PUT", freePath, ok, "tok"); got != 204 || !tun.active(free) {
		t.Fatalf("PUT: %d active=%v", got, tun.active(free))
	}
	// The control plane is unreachable, so a browser connection is reset quickly.
	start := time.Now()
	// The reset can arrive during the handshake or on the first read.
	if conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(free)); err == nil {
		_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n")
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err = bufio.NewReader(conn).ReadByte()
		_ = conn.Close()
		if err == nil {
			t.Fatal("unreachable tunnel answered")
		}
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("unreachable tunnel failed after %s", d)
	}
	if got := call("PUT", freePath, `{"tunnelId":"t2"}`, "tok"); got != 204 {
		t.Fatalf("retarget: %d", got)
	}
	if got := call("DELETE", freePath+"?tunnelId=t1", "", "tok"); got != 204 || !tun.active(free) {
		t.Fatalf("DELETE for a previous tunnel removed the listener: %d", got)
	}
	if got := call("DELETE", freePath+"?tunnelId=t2", "", "tok"); got != 204 || tun.active(free) {
		t.Fatalf("DELETE: %d active=%v", got, tun.active(free))
	}
	waitUntil(t, "port released", func() bool {
		ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(free))
		if err == nil {
			_ = ln.Close()
		}
		return err == nil
	})
	if got := call("PUT", freePath, ok, "tok"); got != 204 {
		t.Fatalf("PUT again: %d", got)
	}
	// Listeners end with the session.
	tun.close()
	if err := tun.listen(free+1, "t3"); !errors.Is(err, errTunnelEnded) {
		t.Fatalf("listen after the session ended: %v", err)
	}
	waitUntil(t, "listener closed", func() bool {
		c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(free))
		if err == nil {
			_ = c.Close()
		}
		return err != nil
	})
	if got := call("PUT", contract.AgentPathTunnels+strconv.Itoa(free), ok, "tok"); got != 409 {
		t.Fatalf("PUT after the session ended: %d", got)
	}
}

func TestEgressAllowsOnlyActiveTunnelPorts(t *testing.T) {
	serve := func(body string) (*httptest.Server, string) {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
		t.Cleanup(s.Close)
		return s, strconv.Itoa(s.Listener.Addr().(*net.TCPAddr).Port)
	}
	_, tunnelPort := serve("dev")
	_, otherPort := serve("secret")
	e, err := newEgress(&contract.Egress{})
	if err != nil {
		t.Fatal(err)
	}
	e.loopback = func(p int) bool { return strconv.Itoa(p) == tunnelPort }
	c := proxyClient(t, e)
	for _, host := range []string{"localhost", "LOCALHOST", "127.0.0.1", "[::1]"} {
		if code := status(t, c, "http://"+host+":"+tunnelPort+"/"); code != 200 {
			t.Errorf("tunnel port via %s: %d", host, code)
		}
		if code := status(t, c, "http://"+host+":"+otherPort+"/"); code != 403 {
			t.Errorf("other loopback port via %s: %d", host, code)
		}
	}
	// A name that only resolves to loopback does not count as the session's loopback.
	if code := status(t, c, "http://127.0.0.2:"+tunnelPort+"/"); code != 403 {
		t.Errorf("127.0.0.2: %d", code)
	}
	// CONNECT (https dev servers) follows the same rule.
	proxy := httptest.NewServer(e)
	defer proxy.Close()
	for port, want := range map[string]string{tunnelPort: "200", otherPort: "403"} {
		conn, err := net.Dial("tcp", strings.TrimPrefix(proxy.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(conn, "CONNECT localhost:"+port+" HTTP/1.1\r\nHost: localhost:"+port+"\r\n\r\n")
		line, _ := bufio.NewReader(conn).ReadString('\n')
		_ = conn.Close()
		if !strings.Contains(line, " "+want+" ") {
			t.Errorf("CONNECT %s: %q", port, line)
		}
	}
	// Without tunnels loopback stays denied, as before.
	e.loopback = nil
	if code := status(t, proxyClient(t, e), "http://localhost:"+tunnelPort+"/"); code != 403 {
		t.Errorf("no tunnels: %d", code)
	}
}
