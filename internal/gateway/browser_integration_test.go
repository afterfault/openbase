// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package gateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/coder/websocket"
)

type devtools struct {
	c  *websocket.Conn
	id int
}

func (d *devtools) call(t *testing.T, method string, params any, session string, result any) {
	t.Helper()
	d.id++
	msg := map[string]any{"id": d.id, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	b, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := d.c.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatalf("%s write: %v", method, err)
	}
	for {
		_, data, err := d.c.Read(ctx)
		if err != nil {
			t.Fatalf("%s read: %v", method, err)
		}
		var reply struct {
			ID     int
			Error  json.RawMessage
			Result json.RawMessage
		}
		if err := json.Unmarshal(data, &reply); err != nil {
			t.Fatal(err)
		}
		if reply.ID != d.id {
			continue
		}
		if reply.Error != nil {
			t.Fatalf("%s: %s", method, reply.Error)
		}
		if result != nil {
			if err := json.Unmarshal(reply.Result, result); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
}
func (d *devtools) evaluate(t *testing.T, js, session string, result any) {
	t.Helper()
	var reply struct {
		Result    struct{ Value json.RawMessage }
		Exception json.RawMessage `json:"exceptionDetails"`
	}
	d.call(t, "Runtime.evaluate", map[string]any{"expression": js, "returnByValue": true}, session, &reply)
	if reply.Exception != nil {
		t.Fatalf("Runtime.evaluate exception: %s", reply.Exception)
	}
	if err := json.Unmarshal(reply.Result.Value, result); err != nil {
		t.Fatal(err)
	}
}

// refused sends a command that must fail and returns its error.
func (d *devtools) refused(t *testing.T, method string, params any) string {
	t.Helper()
	d.id++
	b, err := json.Marshal(map[string]any{"id": d.id, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := d.c.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatalf("%s write: %v", method, err)
	}
	for {
		_, data, err := d.c.Read(ctx)
		if err != nil {
			t.Fatalf("%s read: %v", method, err)
		}
		var reply struct {
			ID    int
			Error json.RawMessage
		}
		if err := json.Unmarshal(data, &reply); err != nil {
			t.Fatal(err)
		}
		if reply.ID != d.id {
			continue
		}
		if reply.Error == nil {
			t.Fatalf("%s succeeded", method)
		}
		return string(reply.Error)
	}
}

func (d *devtools) target(t *testing.T, url string) string {
	t.Helper()
	var v struct{ TargetID string }
	d.call(t, "Target.createTarget", map[string]string{"url": url}, "", &v)
	if v.TargetID == "" {
		t.Fatal("empty target ID")
	}
	return v.TargetID
}

type events struct {
	mu           sync.Mutex
	connected    map[string]int
	disconnected map[string][]contract.DisconnectReason
}

func newEvents() *events {
	return &events{connected: make(map[string]int), disconnected: make(map[string][]contract.DisconnectReason)}
}
func (e *events) ClientConnected(session, id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.connected[session+"/"+id]++
}
func (e *events) ClientDisconnected(session, id string, r contract.DisconnectReason) {
	e.mu.Lock()
	defer e.mu.Unlock()
	k := session + "/" + id
	e.disconnected[k] = append(e.disconnected[k], r)
}
func (e *events) matches(n int, reason contract.DisconnectReason) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.connected) != n || len(e.disconnected) != n {
		return false
	}
	for id, count := range e.connected {
		reasons := e.disconnected[id]
		if count != 1 || !strings.HasPrefix(id, "live/") || len(reasons) != 1 || reasons[0] != reason {
			return false
		}
	}
	return true
}

type logSink chan contract.CDPLogEntry

func (s logSink) AppendCDP(e contract.CDPLogEntry) { s <- e }

func TestBrowserGateway(t *testing.T) {
	s := newStack(t)
	config := contract.SessionConfig{Viewport: contract.Viewport{Width: 1280, Height: 720}, Locale: "fr-FR", Timezone: "Asia/Kolkata", UserAgent: "OpenBase fixture browser",
		Extensions: []contract.ExtensionRef{{ID: "first", ArchiveURL: s.site + "/extension.zip"}, {ID: "second", ArchiveURL: s.site + "/second.zip"}}}
	b := s.browser(t, config)
	s.ready(t, b)
	t.Run("raw_CDP_extensions_and_sandbox", func(t *testing.T) { s.checkBrowser(t, b) })
	t.Run("Playwright_and_Puppeteer", func(t *testing.T) {
		_, base := s.gateway(t, b, 0, nil, nil)
		dir := filepath.Join(s.root, "internal/gateway/testdata/clients")
		mustRun(t, dir, nil, "bun", "install", "--frozen-lockfile")
		out := mustRun(t, dir, []string{"TEST_CDP_URL=" + base + "/connect?signingKey=" + s.signingKey, "TEST_PAGE_URL=" + s.site + "/page"}, "node", "check.mjs")
		t.Log(out)
	})
	t.Run("64_MiB_CDP_message", func(t *testing.T) {
		_, base := s.gateway(t, b, 0, nil, nil)
		suffix := "?signingKey=" + s.signingKey
		root := devtools{c: dial(t, base+"/"+suffix)}
		id := root.target(t, "about:blank")
		page := dial(t, base+"/devtools/page/"+id+suffix)
		const size = 64<<20 + 1
		// A hang guard, not a speed check: under -race this took 24-31 s on a
		// loaded host, too close to the 45 s it used to have.
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		msg := fmt.Sprintf(`{"id":1,"method":"Runtime.evaluate","params":{"expression":"'q'.repeat(%d)","returnByValue":true}}`, size)
		if err := page.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			t.Fatal(err)
		}
		kind, r, err := page.Reader(ctx)
		if err != nil || kind != websocket.MessageText {
			t.Fatalf("large response: %v %v", kind, err)
		}
		n, err := io.Copy(io.Discard, r)
		if err != nil || n < int64(size) {
			t.Fatalf("large CDP response: %d, %v", n, err)
		}
		t.Logf("browser to client: %d bytes", n)
		// CDP ignores extra fields. Send a large, valid command without allocating
		// its full payload in the client or either relay.
		// The gateway pings each connection every 30 s, and this client answers
		// only while it reads. Under load the transfer above can outlast a ping on
		// the idle root connection, so send the command on a fresh one.
		big := dial(t, base+"/"+suffix)
		out, err := big.Writer(ctx, websocket.MessageText)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(out, `{"id":999,"method":"Browser.getVersion","params":{"padding":"`); err != nil {
			t.Fatal(err)
		}
		chunk := bytes.Repeat([]byte{'p'}, 32<<10)
		for range 2049 {
			if _, err = out.Write(chunk); err != nil {
				t.Fatal(err)
			}
		}
		if _, err = io.WriteString(out, `"}}`); err != nil {
			t.Fatal(err)
		}
		if err = out.Close(); err != nil {
			t.Fatal(err)
		}
		_, reply, err := big.Read(ctx)
		if err != nil || !bytes.Contains(reply, []byte(`"product":"Chrome/`)) {
			t.Fatalf("large command was not acknowledged: %v", err)
		}
		t.Logf("client to browser: %d payload bytes", 2049*len(chunk))
		// The root connection sat idle through both transfers and may have
		// missed a ping by now, so close the target on a fresh one too.
		closer := devtools{c: dial(t, base+"/"+suffix)}
		closer.call(t, "Target.closeTarget", map[string]string{"targetId": id}, "", nil)
	})
	t.Run("authentication", func(t *testing.T) { s.checkAuth(t, b) })
	t.Run("lifecycle", func(t *testing.T) { s.checkLifecycle(t, b) })
	t.Run("startup_and_shutdown", func(t *testing.T) { s.checkFailures(t, config) })
	t.Run("Chromium_crash", func(t *testing.T) {
		e := newEvents()
		g, base := s.gateway(t, b, 0, e, nil)
		client := dial(t, base+"/?signingKey="+s.signingKey)
		mustRun(t, "", nil, "docker", "exec", b.name, "sh", "-ec", `kill -KILL "$(readlink /tmp/openbase-*/profile/SingletonLock | sed 's/.*-//')"`)
		s.waitExit(t, b, 70, 7*time.Second)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if _, _, err := client.Read(ctx); err == nil {
			t.Fatal("client still connected")
		}
		until(t, 3*time.Second, func() bool { return g.ActiveConnections("live") == 0 && e.matches(1, contract.DisconnectUpstreamError) })
	})
}

func (s *stack) checkBrowser(t *testing.T, b browser) {
	logs := make(logSink, 64)
	_, base := s.gateway(t, b, 0, nil, logs)
	query := "?signingKey=" + s.signingKey
	root := devtools{c: dial(t, base+"/devtools/browser/opaque"+query)}
	id := root.target(t, "about:blank")
	var attached struct{ SessionID string }
	root.call(t, "Target.attachToTarget", map[string]any{"targetId": id, "flatten": true}, "", &attached)
	page := devtools{c: dial(t, base+"/devtools/page/"+id+query)}
	page.call(t, "Page.navigate", map[string]string{"url": s.site + "/page"}, "", nil)
	var actual struct {
		Width, Height                            int
		Webdriver                                *bool
		Title, Extension, Second, Locale, TZ, UA string
	}
	until(t, 6*time.Second, func() bool {
		root.evaluate(t, `({width:innerWidth,height:innerHeight,webdriver:navigator.webdriver,title:document.title,extension:document.documentElement.dataset.extension || "",second:document.documentElement.dataset.second || "",locale:navigator.language,tz:Intl.DateTimeFormat().resolvedOptions().timeZone,ua:navigator.userAgent})`, attached.SessionID, &actual)
		return actual.Title != "" && actual.Extension == "loaded" && actual.Second == "loaded"
	})
	if actual.Width != 1280 || actual.Height != 720 || actual.Webdriver == nil || *actual.Webdriver || actual.Title != "OpenBase fixture" ||
		actual.Locale != "fr-FR" || (actual.TZ != "Asia/Calcutta" && actual.TZ != "Asia/Kolkata") || actual.UA != "OpenBase fixture browser" {
		t.Fatalf("page environment: %+v", actual)
	}
	t.Logf("viewport=%dx%d webdriver=%t title=%q MV3=%s/%s locale=%s timezone=%s", actual.Width, actual.Height, *actual.Webdriver, actual.Title, actual.Extension, actual.Second, actual.Locale, actual.TZ)
	matched := map[string]bool{}
	until(t, 3*time.Second, func() bool {
		for len(logs) > 0 {
			e := <-logs
			if e.ResponseAt.IsZero() || e.RequestAt.IsZero() || e.SessionID != "live" {
				t.Fatalf("incomplete %s", e.Method)
			}
			switch e.Method {
			case "Target.createTarget":
				matched["browser"] = e.PageID == 0
			case "Runtime.evaluate":
				matched["session"] = e.PageID == 1
			case "Page.navigate":
				matched["page"] = e.PageID == 1 && e.FrameID != "" && e.LoaderID != ""
			}
		}
		return matched["browser"] && matched["session"] && matched["page"]
	})
	err := page.c.Write(t.Context(), websocket.MessageText, []byte(`{"id":9001,"method":"Runtime.evaluate","params":{"expression":"new Promise(() => {})","awaitPromise":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	var ack int
	page.evaluate(t, "42", "", &ack)
	if ack != 42 {
		t.Fatal("pending command fixture failed")
	}
	_ = page.c.CloseNow()
	until(t, 3*time.Second, func() bool {
		for len(logs) > 0 {
			e := <-logs
			if bytes.Contains(e.RequestRaw, []byte(`"id":9001`)) {
				return e.ResponseAt.IsZero() && e.ResponseRaw == nil && e.PageID == 1
			}
		}
		return false
	})
	// chrome: pages, chrome://sandbox included, are refused in every
	// session, so the renderer sandbox is read from the processes: each
	// renderer has its own PID namespace, seccomp-BPF and a network
	// namespace with only loopback.
	if msg := root.refused(t, "Target.createTarget", map[string]string{"url": "chrome://sandbox"}); !strings.Contains(msg, "chrome: pages are not available") {
		t.Fatalf("chrome://sandbox was not refused: %s", msg)
	}
	// Local files are refused by the filter too, whatever the image's
	// managed policy says (chromium-headless-shell reads none).
	for _, u := range []string{"file:///etc/passwd", "FILE:/proc/self/environ", "view-source:file:///etc/hostname"} {
		if msg := root.refused(t, "Target.createTarget", map[string]string{"url": u}); !strings.Contains(msg, "file: pages are not available") {
			t.Fatalf("%s was not refused: %s", u, msg)
		}
	}
	sandbox := mustRun(t, "", nil, "docker", "exec", b.name, "sh", "-c", `for p in $(ps -eo pid=,args= | awk '/--type=renderer/ && !/awk/ {print $1}'); do
  echo "renderer $(awk '/^NSpid:/{print NF-1}' /proc/$p/status) $(awk '/^Seccomp:/{print $2}' /proc/$p/status) $(tail -n +3 /proc/$p/net/dev | wc -l)"
done 2>/dev/null
echo "browser $(tail -n +3 /proc/self/net/dev | wc -l)"`)
	t.Logf("renderer sandbox (PID levels, seccomp mode, interfaces):\n%s", sandbox)
	renderers := 0
	for line := range strings.Lines(sandbox) {
		f := strings.Fields(line)
		switch {
		case len(f) == 2 && f[0] == "browser":
			if n, _ := strconv.Atoi(f[1]); n < 2 {
				t.Fatalf("browser network namespace has %s interfaces; the check cannot tell it from a renderer's", f[1])
			}
		case len(f) == 4 && f[0] == "renderer":
			renderers++
			levels, _ := strconv.Atoi(f[1])
			ifaces, _ := strconv.Atoi(f[3])
			if levels < 2 || f[2] != "2" || ifaces != 1 {
				t.Fatalf("renderer is not sandboxed: %s", line)
			}
		}
	}
	if renderers == 0 {
		t.Fatal("no renderer processes found")
	}
	root.call(t, "Target.closeTarget", map[string]string{"targetId": id}, "", nil)
	state := mustRun(t, "", nil, "docker", "exec", b.name, "sh", "-ec", `cat /proc/1/comm; awk '/^CapEff:|^NoNewPrivs:|^Seccomp:/{print $1,$2}' /proc/1/status; ps -eo stat,comm | awk '$1 ~ /^Z/ {print "zombie", $2}'`)
	if !strings.Contains(state, "tini") || !strings.Contains(state, "CapEff: 0000000000000000") || !strings.Contains(state, "NoNewPrivs: 1") || !strings.Contains(state, "Seccomp: 2") || strings.Contains(state, "zombie") {
		t.Fatalf("container processes:\n%s", state)
	}
	t.Log(state)
	// Inspect only names in the two service process environments. Never print values.
	mustRun(t, "", nil, "docker", "exec", b.name, "sh", "-ec", `for f in /proc/1/environ /proc/$(pidof openbase-agent)/environ; do
		test -r "$f"
		if tr '\000' '\n' < "$f" | cut -d= -f1 | grep -qx OPENBASE_AGENT_TOKEN; then exit 1; fi
	done`)
	code, data, err := s.request(t.Context(), b, contract.AgentPathInfo, s.token)
	var info contract.AgentInfo
	if err != nil || code != 200 || json.Unmarshal(data, &info) != nil || info.SessionID != "live" || info.AgentVersion == "" || len(info.Pages) == 0 {
		t.Fatal("invalid /v1/info")
	}
}

func (s *stack) checkAuth(t *testing.T, b browser) {
	_, base := s.gateway(t, b, 0, nil, nil)
	for _, tc := range []struct {
		query string
		want  int
	}{
		{"?signingKey=invalid", 401}, {"?apiKey=" + s.apiKey + "&sessionId=missing", 404}, {"?apiKey=" + s.apiKey + "&sessionId=finished", 410},
		{"?signingKey=invalid&apiKey=" + s.apiKey + "&sessionId=live", 401}, {"", 401},
	} {
		conn, resp, err := websocket.Dial(t.Context(), base+"/"+tc.query, nil)
		if conn != nil {
			_ = conn.CloseNow()
		}
		if err == nil || resp == nil || resp.StatusCode != tc.want {
			t.Fatalf("expected status %d", tc.want)
		}
		var body struct {
			Status         int `json:"statusCode"`
			Error, Message string
		}
		err = json.NewDecoder(resp.Body).Decode(&body)
		_ = resp.Body.Close()
		if err != nil || body.Status != tc.want || body.Error != http.StatusText(tc.want) || body.Message == "" {
			t.Fatalf("invalid error body for %d", tc.want)
		}
	}
	for _, path := range []string{"/", "/connect", "/devtools/browser", "/devtools/browser/test", "/devtools/page/test"} {
		r, err := http.Get("http" + strings.TrimPrefix(base, "ws") + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != 400 {
			t.Fatalf("%s non-upgrade = %d", path, r.StatusCode)
		}
	}
	header := http.Header{"X-Bb-Api-Key": []string{s.apiKey}}
	c, _, err := websocket.Dial(t.Context(), base+"/devtools/browser?sessionId=live", &websocket.DialOptions{HTTPHeader: header}) //nolint:bodyclose // Dial owns the response body.
	if err != nil {
		t.Fatal("legacy key header unsuccessful")
	}
	_ = c.CloseNow()
	for _, path := range []string{"/healthz", "/v1/info", "/cdp", "/cdp/page/abc", "/unknown"} {
		code, _, err := s.request(t.Context(), b, path, "")
		if err != nil || code != 401 {
			t.Fatalf("%s missing agent token: %d %v", path, code, err)
		}
	}
	u, err := url.Parse(b.addr)
	if err != nil {
		t.Fatal(err)
	}
	exposed, err := net.DialTimeout("tcp", net.JoinHostPort(u.Hostname(), "9222"), time.Second)
	if err == nil {
		_ = exposed.Close()
		t.Fatal("raw Chromium CDP reachable across session network")
	}
	t.Log("upgrade status 400; signing key 401; unknown session 404; ended session 410; all agent routes 401 without token")
}

func (s *stack) checkLifecycle(t *testing.T, b browser) {
	query := "?signingKey=" + s.signingKey
	e := newEvents()
	g, base := s.gateway(t, b, 0, e, nil)
	clients := []*websocket.Conn{dial(t, base+"/"+query), dial(t, base+"/connect?apiKey="+s.apiKey+"&sessionId=live")}
	for _, c := range clients {
		d := devtools{c: c}
		d.call(t, "Browser.getVersion", map[string]any{}, "", nil)
	}
	if g.ActiveConnections("live") != 2 {
		t.Fatal("active count is not two")
	}
	g.CloseSession("live", contract.DisconnectSessionEnded)
	for _, c := range clients {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		_, _, err := c.Read(ctx)
		cancel()
		var ce websocket.CloseError
		if !errors.As(err, &ce) || ce.Code != websocket.StatusGoingAway || ce.Reason != "session_ended" {
			t.Fatalf("release close: %v", err)
		}
	}
	until(t, 3*time.Second, func() bool { return e.matches(2, contract.DisconnectSessionEnded) && g.ActiveConnections("live") == 0 })
	e = newEvents()
	_, base = s.gateway(t, b, 2*time.Second, e, nil)
	idle := devtools{c: dial(t, base+"/"+query)}
	time.Sleep(1200 * time.Millisecond)
	idle.call(t, "Browser.getVersion", map[string]any{}, "", nil)
	// The client reader also processes control frames. A peer ping just before
	// the deadline must refresh inactivity, even with no following data reply.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	closed := make(chan error, 1)
	go func() { _, _, err := idle.c.Read(ctx); closed <- err }()
	time.Sleep(1100 * time.Millisecond)
	if err := idle.c.Ping(ctx); err != nil {
		t.Fatalf("peer ping: %v", err)
	}
	start := time.Now()
	err := <-closed
	if websocket.CloseStatus(err) != websocket.StatusGoingAway || time.Since(start) < 1800*time.Millisecond {
		t.Fatalf("idle timer after peer ping: %v", err)
	}
	until(t, 2*time.Second, func() bool { return e.matches(1, contract.DisconnectIdleTimeout) })
	e = newEvents()
	_, base = s.gateway(t, b, 0, e, nil)
	reconnected := devtools{c: dial(t, base+"/"+query)}
	reconnected.call(t, "Browser.getVersion", map[string]any{}, "", nil)
	_ = reconnected.c.CloseNow()
	until(t, 2*time.Second, func() bool { return e.matches(1, contract.DisconnectClientClosed) })
	t.Log("two clients closed with 1001 session_ended; idle_timeout after 2s; fresh gateway reconnected; observers exactly once")
}

// stoppedAt returns when the agent logged its exit.
func stoppedAt(t *testing.T, logs string) time.Time {
	t.Helper()
	for line := range strings.Lines(logs) {
		var entry struct {
			Time time.Time
			Msg  string
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == "session agent stopped" {
			return entry.Time
		}
	}
	t.Fatalf("no exit in agent log: %s", logs)
	return time.Time{}
}

func (s *stack) checkFailures(t *testing.T, cfg contract.SessionConfig) {
	cfg.Extensions = []contract.ExtensionRef{{ID: "bad", ArchiveURL: s.site + "/unsafe.zip"}}
	bad := s.browser(t, cfg)
	s.waitExit(t, bad, 64, 8*time.Second)
	cfg.Extensions = nil
	cfg.Headless = true
	brokenDir := t.TempDir()
	// The immutable image normally resolves Chromium directly. Substitute a wrapper
	// that passes an invalid CDP port to the real binary to exercise the startup deadline.
	err := os.WriteFile(filepath.Join(brokenDir, "chromium"), []byte("#!/bin/sh\nexec /usr/lib/chromium/chromium \"$@\" --remote-debugging-port=-1\n"), 0755)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(brokenDir, 0755); err != nil {
		t.Fatal(err)
	}
	broken := s.browser(t, cfg, "--mount", "type=bind,src="+brokenDir+",dst=/fixture-bin,readonly", "-e", "PATH=/fixture-bin:/usr/lib/chromium:/usr/local/bin:/usr/bin:/bin")
	until(t, 4*time.Second, func() bool {
		status, _, _ := s.request(t.Context(), broken, contract.AgentPathHealth, s.token)
		return status == 503
	})
	s.waitExit(t, broken, 69, 22*time.Second)
	good := s.browser(t, cfg)
	s.ready(t, good)
	_, base := s.gateway(t, good, 0, nil, nil)
	query := "?signingKey=" + s.signingKey
	root := devtools{c: dial(t, base+"/"+query)}
	id := root.target(t, "about:blank")
	page := devtools{c: dial(t, base+"/devtools/page/"+id+query)}
	var view struct {
		Width, Height int
		Webdriver     *bool
	}
	page.evaluate(t, `({width:innerWidth,height:innerHeight,webdriver:navigator.webdriver})`, "", &view)
	if view.Width != cfg.Viewport.Width || view.Height != cfg.Viewport.Height || view.Webdriver == nil || *view.Webdriver {
		t.Fatalf("headless viewport: %+v", view)
	}
	t.Logf("headless viewport=%dx%d native webdriver=%t", view.Width, view.Height, *view.Webdriver)
	start := time.Now()
	mustRun(t, "", nil, "docker", "kill", "--signal=TERM", good.name)
	s.waitExit(t, good, 0, 7*time.Second)
	t.Logf("headless SIGTERM completed in %v", time.Since(start).Round(time.Millisecond))
	stuck := s.browser(t, cfg)
	s.ready(t, stuck)
	mustRun(t, "", nil, "docker", "exec", stuck.name, "sh", "-ec", `kill -STOP "$(readlink /tmp/openbase-*/profile/SingletonLock | sed 's/.*-//')"`)
	start = time.Now()
	mustRun(t, "", nil, "docker", "kill", "--signal=TERM", stuck.name)
	signalled := time.Now()
	// The escalation is timed to the agent's own exit log: Docker's teardown
	// after it can take seconds more on a loaded host.
	s.waitExit(t, stuck, 0, 30*time.Second)
	stopped := stoppedAt(t, s.logs(t, stuck))
	if stopped.Sub(start) < 5*time.Second || stopped.Sub(signalled) > 7*time.Second {
		t.Fatalf("stalled Chromium escalation took %v to %v", stopped.Sub(signalled), stopped.Sub(start))
	}
	t.Logf("stalled Chromium SIGKILL escalation completed in %v", stopped.Sub(start).Round(time.Millisecond))
	limited := s.browser(t, cfg, "--memory", "32m", "--memory-swap", "32m")
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	exit, err := command(ctx, "", nil, "", "docker", "wait", limited.name)
	if err != nil || (exit != "69" && exit != "137" && exit != "70") {
		t.Fatalf("memory-limited browser exit %q %v", exit, err)
	}
	oom := mustRun(t, "", nil, "docker", "inspect", "--format", "{{.State.OOMKilled}}", limited.name)
	if oom != "true" {
		t.Fatalf("expected Docker OOMKilled, got %s (exit %s)", oom, exit)
	}
	t.Logf("32 MiB cgroup: Docker OOMKilled=%s, exit=%s", oom, exit)
	cfg.Headless = false
	display := s.browser(t, cfg)
	s.ready(t, display)
	mustRun(t, "", nil, "docker", "exec", display.name, "sh", "-ec", `kill -KILL "$(cat /tmp/.X99-lock)"`)
	s.waitExit(t, display, 70, 7*time.Second)
}
