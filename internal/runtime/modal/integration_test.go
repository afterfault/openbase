// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package modal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
)

// Real-Modal tests. They run only with a Modal token and a published image;
// CI has neither, so they skip there with the reason shown.
//
//	MODAL_TOKEN_ID, MODAL_TOKEN_SECRET  Modal credentials
//	OPENBASE_TEST_MODAL_IMAGE           published image (openbase modal image)
//	OPENBASE_TEST_MODAL_INBOUND         this machine's public address(es), CIDR
//	OPENBASE_TEST_MODAL_ENVIRONMENT     optional; the token's default otherwise
func realDriver(t *testing.T, mutate func(*Config)) (*Driver, *Client) {
	t.Helper()
	for _, k := range []string{"MODAL_TOKEN_ID", "OPENBASE_TEST_MODAL_IMAGE", "OPENBASE_TEST_MODAL_INBOUND"} {
		if os.Getenv(k) == "" {
			t.Skipf("real Modal test skipped: %s is not set (needs a Modal token, a published browser image and this machine's public CIDR)", k)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	api, err := Connect(ctx, os.Getenv("OPENBASE_TEST_MODAL_ENVIRONMENT"), "openbase-itest", nil)
	if err != nil {
		t.Fatal(err)
	}
	run := fmt.Sprintf("itest-%d", time.Now().UnixNano())
	cfg := Config{
		Image: os.Getenv("OPENBASE_TEST_MODAL_IMAGE"), Installation: "openbase-itest", Run: run,
		CPU: 1, MemoryMiB: 2048, MaxLifetime: 10 * time.Minute, IdleTimeout: 5 * time.Minute,
		InboundCIDRs: strings.Split(os.Getenv("OPENBASE_TEST_MODAL_INBOUND"), ","),
		ControlURL:   "https://control.openbase.invalid", Env: ImageEnv, Snapshots: true,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	d, err := New(api, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if n, err := Sweep(ctx, api, cfg.Installation, run); err != nil || n > 0 {
			t.Logf("cleanup swept %d sandboxes (error %v)", n, err)
		}
		// Modal's list lags a terminate by a few seconds; wait for it to settle.
		var left []Box
		for deadline := time.Now().Add(90 * time.Second); ; {
			left, err = api.List(ctx, map[string]string{TagOpenBase: "1", TagRun: run})
			if err != nil || len(left) == 0 || time.Now().After(deadline) {
				break
			}
			time.Sleep(5 * time.Second)
		}
		if err != nil || len(left) > 0 {
			t.Errorf("sandboxes left after cleanup: %d (error %v)", len(left), err)
		}
		api.Close()
	})
	return d, api
}

func launch(id string, eg *contract.Egress) runtime.Launch {
	return runtime.Launch{SessionID: id, Token: "tok-" + id + "-0123456789abcdef", ControlURL: "https://control.openbase.invalid",
		Config: contract.SessionConfig{Viewport: contract.Viewport{Width: 1024, Height: 768}, Headless: true, Egress: eg}}
}

func get(ctx context.Context, url, token string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, b, err
}

func waitHealthy(t *testing.T, agent, token string, within time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	for {
		code, _, err := get(ctx, agent+contract.AgentPathHealth, token)
		if err == nil && code == 200 {
			return time.Since(start)
		}
		if ctx.Err() != nil {
			t.Fatalf("agent never became healthy (last %d %v)", code, err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// cdp is a minimal CDP client over one agent WebSocket.
type cdp struct {
	c  *websocket.Conn
	id int
}

func dial(ctx context.Context, t *testing.T, agent, path, token string) *cdp {
	t.Helper()
	//nolint:bodyclose // Dial owns the response body.
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(agent, "http")+path, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	if err != nil {
		t.Fatal(err)
	}
	c.SetReadLimit(16 << 20)
	t.Cleanup(func() { _ = c.CloseNow() })
	return &cdp{c: c}
}

func (p *cdp) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	p.id++
	b, _ := json.Marshal(map[string]any{"id": p.id, "method": method, "params": params})
	if err := p.c.Write(ctx, websocket.MessageText, b); err != nil {
		return nil, err
	}
	for {
		_, data, err := p.c.Read(ctx)
		if err != nil {
			return nil, err
		}
		var m struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &m) != nil || m.ID != p.id {
			continue
		}
		if m.Error != nil {
			return nil, errors.New(m.Error.Message)
		}
		return m.Result, nil
	}
}

func (p *cdp) eval(ctx context.Context, t *testing.T, expr string) string {
	t.Helper()
	r, err := p.call(ctx, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true})
	if err != nil {
		t.Fatalf("evaluate %q: %v", expr, err)
	}
	var v struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
	}
	_ = json.Unmarshal(r, &v)
	return fmt.Sprint(v.Result.Value)
}

func page(ctx context.Context, t *testing.T, agent, token string) *cdp {
	t.Helper()
	code, body, err := get(ctx, agent+contract.AgentPathInfo, token)
	if err != nil || code != 200 {
		t.Fatalf("agent info: %d %v", code, err)
	}
	var info contract.AgentInfo
	if err := json.Unmarshal(body, &info); err != nil || len(info.Pages) == 0 {
		t.Fatalf("agent info has no page: %s", body)
	}
	return dial(ctx, t, agent, contract.AgentPathPageCDP+info.Pages[0].ID, token)
}

func TestModalSessionStartsAndServesCDP(t *testing.T) {
	d, _ := realDriver(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	l := launch("itest-boot", nil)
	t0 := time.Now()
	inst, err := d.Start(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("create+tunnel %v", time.Since(t0))
	if !strings.HasPrefix(inst.AgentURL, "https://") {
		t.Fatalf("agent URL %q is not an encrypted tunnel", inst.AgentURL)
	}
	// No token: the agent refuses, so the tunnel alone exposes nothing.
	if code, _, err := get(ctx, inst.AgentURL+contract.AgentPathInfo, ""); err == nil && code != http.StatusUnauthorized {
		t.Fatalf("agent answered %d without a token", code)
	}
	ready := waitHealthy(t, inst.AgentURL, l.Token, 3*time.Minute)
	t.Logf("healthy after %v more (total %v)", ready, time.Since(t0))
	b := dial(ctx, t, inst.AgentURL, contract.AgentPathBrowserCDP, l.Token)
	v, err := b.call(ctx, "Browser.getVersion", nil)
	if err != nil || !strings.Contains(string(v), "Chrome") {
		t.Fatalf("Browser.getVersion: %s %v", v, err)
	}
	t.Logf("first CDP command at %v", time.Since(t0))
	got, err := d.Inspect(ctx, inst.ID)
	if err != nil || !got.Running || got.SessionID != l.SessionID || got.AgentURL != inst.AgentURL {
		t.Fatalf("inspect: %+v %v", got, err)
	}
	if err := d.Remove(ctx, inst.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.Remove(ctx, inst.ID); err != nil {
		t.Fatalf("second remove: %v", err)
	}
	if got, err := d.Inspect(ctx, inst.ID); err == nil && got.Running {
		t.Fatalf("sandbox still running after remove: %+v", got)
	}
}

// exec runs a command in the sandbox as root, outside the agent and its
// proxy, so it sees only Modal's network policy.
func exec(ctx context.Context, t *testing.T, api *Client, id string, cmd ...string) (int, string) {
	t.Helper()
	sb, err := api.box(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	p, err := sb.Exec(ctx, cmd, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(p.Stdout)
	code, err := p.Wait(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	return code, string(out)
}

func tcp(addr string) []string {
	host, port, _ := strings.Cut(addr, ":")
	return []string{"timeout", "8", "bash", "-c", "exec 3<>/dev/tcp/" + host + "/" + port}
}

func TestModalEgressDefaultBlocksPrivateRanges(t *testing.T) {
	d, api := realDriver(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	inst, err := d.Start(ctx, launch("itest-cidr", &contract.Egress{}))
	if err != nil {
		t.Fatal(err)
	}
	for addr, open := range map[string]bool{"1.1.1.1:443": true, "169.254.169.254:80": false, "10.0.0.1:80": false, "192.168.1.1:80": false} {
		code, _ := exec(ctx, t, api, inst.ID, tcp(addr)...)
		if (code == 0) != open {
			t.Errorf("connect %s: exit %d, want open=%v", addr, code, open)
		}
	}
}

func TestModalEgressDomainAllowlist(t *testing.T) {
	d, api := realDriver(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	inst, err := d.Start(ctx, launch("itest-domain", &contract.Egress{AllowedDomains: []string{"example.com"}}))
	if err != nil {
		t.Fatal(err)
	}
	fetch := func(url string) string {
		_, out := exec(ctx, t, api, inst.ID, "timeout", "40", "chromium", "--headless=new", "--no-sandbox", "--disable-gpu", "--dump-dom", url)
		return out
	}
	if out := fetch("https://example.com/"); !strings.Contains(out, "Example Domain") {
		t.Errorf("allowed domain did not load: %.200q", out)
	}
	if out := fetch("https://www.wikipedia.org/"); strings.Contains(strings.ToLower(out), "wikipedia") {
		t.Errorf("a domain outside the allowlist loaded: %.200q", out)
	}
	// Code that bypasses the agent's proxy (exec runs beside it) meets
	// Modal's filter directly.
	domainModeFloor(ctx, t, api, inst.ID, "example.com")
}

// tlsSubject is the certificate subject a TLS handshake to addr with the
// SNI name gets, or "" when there is none.
func tlsSubject(ctx context.Context, t *testing.T, api *Client, id, addr, sni string) string {
	_, out := exec(ctx, t, api, id, "bash", "-c", "echo | timeout 15 openssl s_client -connect "+addr+" -servername "+sni+" 2>&1 | grep -m1 '^subject='")
	return strings.TrimSpace(out)
}

// domainModeFloor checks what a domain allowlist leaves reachable. Modal's
// domain filter answers every TCP connect on 443 and routes the TLS session
// by its SNI name, never to the dialled address; anything else, private
// ranges and metadata included, is closed. A CIDR allowlist beside it would
// widen this: Modal allows what either list allows (measured, see
// docs/runtimes/modal.md).
func domainModeFloor(ctx context.Context, t *testing.T, api *Client, id, allowed string) {
	t.Helper()
	for _, addr := range []string{"169.254.169.254:80", "169.254.169.254:443", "10.0.0.1:80", "192.168.1.1:80", "1.1.1.1:80", "8.8.8.8:53"} {
		if code, _ := exec(ctx, t, api, id, tcp(addr)...); code == 0 {
			t.Errorf("TCP to %s connected under a domain allowlist", addr)
		}
	}
	for _, c := range [][2]string{{"1.1.1.1:443", "one.one.one.one"}, {"www.wikipedia.org:443", "www.wikipedia.org"}, {"169.254.169.254:443", allowed}} {
		if s := tlsSubject(ctx, t, api, id, c[0], c[1]); s != "" {
			t.Errorf("TLS to %s as %s outside the allowlist got a certificate: %s", c[0], c[1], s)
		}
	}
	if allowed == "" {
		return
	}
	if s := tlsSubject(ctx, t, api, id, allowed+":443", allowed); !strings.Contains(s, allowed) {
		t.Errorf("TLS to the allowed %s: %q", allowed, s)
	}
	// An allowed name on another host's address still reaches the allowed
	// host, by name: the dialled address is never used.
	if s := tlsSubject(ctx, t, api, id, "1.1.1.1:443", allowed); !strings.Contains(s, allowed) {
		t.Errorf("TLS to 1.1.1.1 as %s: %q", allowed, s)
	}
}

// OPENBASE_MODAL_EGRESS=none: a sandbox reaches only the control plane.
func TestModalEgressNoneReachesOnlyTheControlPlane(t *testing.T) {
	d, api := realDriver(t, func(c *Config) { c.BlockEgress = true })
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	inst, err := d.Start(ctx, launch("itest-none", nil))
	if err != nil {
		t.Fatal(err)
	}
	domainModeFloor(ctx, t, api, inst.ID, "")
	if s := tlsSubject(ctx, t, api, inst.ID, "example.com:443", "example.com"); s != "" {
		t.Errorf("egress none reached example.com: %s", s)
	}
}

// Modal ends a sandbox with no tunnel or exec traffic after its idle
// timeout. A keepAlive session waiting for its client has none, and must
// outlive it; a session that is not keepAlive still gets the timeout.
func TestModalIdleKeepAliveSessionSurvives(t *testing.T) {
	d, api := realDriver(t, func(c *Config) { c.IdleTimeout = 20 * time.Second })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	kept := launch("itest-keepalive", nil)
	kept.KeepAlive = true
	k, err := d.Start(ctx, kept)
	if err != nil {
		t.Fatal(err)
	}
	p, err := d.Start(ctx, launch("itest-idle", nil))
	if err != nil {
		t.Fatal(err)
	}
	waitHealthy(t, k.AgentURL, kept.Token, 2*time.Minute)
	idleFrom := time.Now()
	time.Sleep(90 * time.Second) // more than four idle timeouts with no traffic
	code, err := api.Poll(ctx, p.ID)
	if err != nil || code == nil {
		t.Errorf("the plain sandbox outlived its 20s idle timeout (exit %v, %v): the control is broken", code, err)
	}
	if code, err := api.Poll(ctx, k.ID); err != nil || code != nil {
		t.Fatalf("keepAlive sandbox ended after %v idle (error %v)", time.Since(idleFrom).Round(time.Second), err)
	}
	waitHealthy(t, k.AgentURL, kept.Token, time.Minute)
	t.Logf("keepAlive sandbox served after %v with no traffic; the plain one ended", time.Since(idleFrom).Round(time.Second))
}

func TestModalRefusesWhatItCannotEnforce(t *testing.T) {
	d, api := realDriver(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for name, eg := range map[string]*contract.Egress{
		"private trusted proxy": {Routes: []contract.ProxyRoute{{Server: "http://10.1.2.3:3128", Trusted: true}}},
		"private allow range":   {Allow: []string{"10.0.0.0/8"}},
		"ip in domain mode":     {AllowedDomains: []string{"example.com"}, Routes: []contract.ProxyRoute{{Server: "http://203.0.113.9:3128"}}},
	} {
		_, err := d.Start(ctx, launch("itest-refuse", eg))
		if !errors.Is(err, runtime.ErrUnsupported) {
			t.Errorf("%s: err %v, want ErrUnsupported", name, err)
		}
	}
	left, err := api.List(ctx, map[string]string{TagOpenBase: "1", TagRun: d.cfg.Run})
	if err != nil || len(left) != 0 {
		t.Fatalf("a refused session created sandboxes: %d %v", len(left), err)
	}
}

// TestModalForkKeepsMemoryState checkpoints a browser holding in-memory JS
// state, cookies and localStorage, starts five copies and checks each has the
// state and then diverges on its own.
func TestModalForkKeepsMemoryState(t *testing.T) {
	d, _ := realDriver(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	l := launch("itest-fork", &contract.Egress{})
	inst, err := d.Start(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	waitHealthy(t, inst.AgentURL, l.Token, 3*time.Minute)
	p := page(ctx, t, inst.AgentURL, l.Token)
	if _, err := p.call(ctx, "Page.navigate", map[string]any{"url": "https://example.com/"}); err != nil {
		t.Fatal(err)
	}
	for p.eval(ctx, t, "document.readyState") != "complete" {
		time.Sleep(200 * time.Millisecond)
	}
	p.eval(ctx, t, `window.counter = 41; document.cookie = "fork=yes; max-age=3600"; localStorage.setItem("fork", "kept"); "ok"`)
	t0 := time.Now()
	snap, err := d.Checkpoint(ctx, inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("checkpoint %v", time.Since(t0))
	const n = 5
	type fork struct {
		inst runtime.Instance
		page *cdp
	}
	forks := make([]fork, n)
	errs := make(chan error, n)
	t1 := time.Now()
	for i := range forks {
		go func() {
			fi, err := d.Restore(ctx, snap, fmt.Sprintf("itest-fork-%d", i))
			forks[i].inst = fi
			errs <- err
		}()
	}
	for range n {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	for i := range forks {
		// The restored agent keeps the identity it had at the checkpoint.
		waitHealthy(t, forks[i].inst.AgentURL, l.Token, 3*time.Minute)
		forks[i].page = page(ctx, t, forks[i].inst.AgentURL, l.Token)
	}
	t.Logf("fork-%d ready %v", n, time.Since(t1))
	for i, f := range forks {
		got := f.page.eval(ctx, t, `[window.counter, document.cookie, localStorage.getItem("fork")].join("|")`)
		if got != "41|fork=yes|kept" {
			t.Fatalf("fork %d state %q", i, got)
		}
		f.page.eval(ctx, t, fmt.Sprintf(`window.counter = %d; localStorage.setItem("fork", "f%d"); "ok"`, 100+i, i))
	}
	for i, f := range forks {
		want := fmt.Sprintf("%d|f%d", 100+i, i)
		if got := f.page.eval(ctx, t, `window.counter + "|" + localStorage.getItem("fork")`); got != want {
			t.Errorf("fork %d after diverging: %q, want %q", i, got, want)
		}
	}
	if got, err := d.Inspect(ctx, inst.ID); err == nil && got.Running {
		t.Errorf("the source sandbox still runs after its memory snapshot")
	}
}
