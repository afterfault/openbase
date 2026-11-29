// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/coder/websocket"
)

type sink struct {
	mu  sync.Mutex
	got []contract.NavigationViolation
}

func (s *sink) add(v contract.NavigationViolation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, v)
}

func (s *sink) list() []contract.NavigationViolation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]contract.NavigationViolation(nil), s.got...)
}

func navEgress(t *testing.T, cfg *contract.Egress) (*egress, *sink) {
	t.Helper()
	e, err := newEgress(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := &sink{}
	e.report = s.add
	return e, s
}

func policy(layers ...contract.NavigationRules) *contract.NavigationPolicy {
	return &contract.NavigationPolicy{Layers: layers}
}

func loopbackTarget(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok "+r.URL.Path) }))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	return port
}

func TestEgressCanonicalHostForms(t *testing.T) {
	// Every spelling of the blocked host meets the same rule, whatever form
	// the request used.
	e, s := navEgress(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Navigation: policy(contract.NavigationRules{BlockedDomains: []string{"127.0.0.1", "xn--mnchen-3ya.de", "example.com"}})})
	for _, addr := range []string{"127.0.0.1:80", "2130706433:80", "0x7f.1:80", "017700000001:80", "0x7f000001:80", "127.1:80", "[::ffff:127.0.0.1]:80",
		"münchen.de:443", "MÜNCHEN.DE.:443", "xn--mnchen-3ya.de:443", "EXAMPLE.com.:443", "www.example.com:443", "ｅｘａｍｐｌｅ.com:443"} {
		if _, err := e.open(context.Background(), addr); !errors.Is(err, errDenied) {
			t.Errorf("%s: got %v, want denied", addr, err)
		}
	}
	for _, addr := range []string{"bad host:80", "a.com:0", "a.com:65536", "a.com:+80", "a.com:x", "a%2ecom:80"} {
		if _, err := e.open(context.Background(), addr); !errors.Is(err, errDenied) {
			t.Errorf("%s: got %v, want denied", addr, err)
		}
	}
	got := s.list()
	if len(got) == 0 || got[0].Kind != contract.ViolationDomain || got[0].Source != contract.SourceProxy || got[0].Rule != "127.0.0.1" || got[0].Target != "127.0.0.1:80" {
		t.Fatalf("first violation %+v", got)
	}
	if got[1].Target != "127.0.0.1:80" {
		t.Fatalf("decimal form reported as %q, want the canonical host", got[1].Target)
	}
}

func TestEgressNavigationOverHTTP(t *testing.T) {
	port := loopbackTarget(t)
	e, s := navEgress(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Navigation: policy(
		contract.NavigationRules{AllowedDomains: []string{"example.com", "other.org"}, BlockedURLs: []string{"http://*/secret*"}},
		contract.NavigationRules{BlockedDomains: []string{"other.org"}})})
	e.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	c := proxyClient(t, e)
	if code := status(t, c, "http://www.example.com:"+port+"/ok"); code != 200 {
		t.Fatalf("allowed URL: %d", code)
	}
	for _, u := range []string{"http://example.com:" + port + "/secret/x?token=1", "http://example.com:" + port + "/%73ecret", "http://example.com:" + port + "/a/../secret",
		"http://other.org:" + port + "/", "http://third.net:" + port + "/"} {
		if code := status(t, c, u); code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", u, code)
		}
	}
	got := s.list()
	if len(got) != 5 {
		t.Fatalf("violations %+v", got)
	}
	if got[0].Kind != contract.ViolationURL || got[0].Rule != "http://*/secret*" || strings.Contains(got[0].Target, "token") {
		t.Fatalf("url violation %+v", got[0])
	}
	if got[3].Rule != "other.org" || got[4].Rule != "allowedDomains" {
		t.Fatalf("domain violations %+v", got[3:])
	}
}

func TestEgressPrivateNetworkReported(t *testing.T) {
	port := loopbackTarget(t)
	e, s := navEgress(t, &contract.Egress{})
	if code := status(t, proxyClient(t, e), "http://127.0.0.1:"+port+"/"); code != http.StatusForbidden {
		t.Fatalf("loopback reachable: %d", code)
	}
	if got := s.list(); len(got) != 1 || got[0].Kind != contract.ViolationPrivateNetwork {
		t.Fatalf("violations %+v", got)
	}
}

// TestEgressDNSRebinding uses a fake resolver whose answer changes between
// lookups, the way a rebinding attacker's DNS server does. The proxy
// resolves once per connection and dials the address it checked, so a
// second answer never reaches the dialer.
func TestEgressDNSRebinding(t *testing.T) {
	port := loopbackTarget(t)
	rebind := func(first, later string) (func(context.Context, string) ([]netip.Addr, error), *atomic.Int32) {
		var n atomic.Int32
		return func(context.Context, string) ([]netip.Addr, error) {
			if n.Add(1) == 1 {
				return []netip.Addr{netip.MustParseAddr(first)}, nil
			}
			return []netip.Addr{netip.MustParseAddr(later)}, nil
		}, &n
	}
	// Checked private, then rebound to an allowed address: still refused.
	e, s := navEgress(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}})
	lookup, n := rebind("10.0.0.1", "127.0.0.1")
	e.lookup = lookup
	if code := status(t, proxyClient(t, e), "http://rebind.test:"+port+"/"); code != http.StatusForbidden {
		t.Fatalf("rebound name reached the target: %d", code)
	}
	if n.Load() != 1 || len(s.list()) != 1 || s.list()[0].Kind != contract.ViolationPrivateNetwork {
		t.Fatalf("lookups %d, violations %+v", n.Load(), s.list())
	}
	// Checked allowed, then rebound to metadata: the checked address is dialed.
	e2, _ := navEgress(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}})
	lookup2, n2 := rebind("127.0.0.1", "169.254.169.254")
	e2.lookup = lookup2
	if code := status(t, proxyClient(t, e2), "http://rebind.test:"+port+"/"); code != 200 {
		t.Fatalf("checked address not used: %d", code)
	}
	if n2.Load() != 1 {
		t.Fatalf("resolved %d times", n2.Load())
	}
	// A mixed answer never falls through to the private address.
	e3, _ := navEgress(t, &contract.Egress{})
	e3.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")}, nil
	}
	if code := status(t, proxyClient(t, e3), "http://rebind.test:"+port+"/"); code != http.StatusForbidden {
		t.Fatalf("mixed answer: %d", code)
	}
}

func TestEgressConfigureSwaps(t *testing.T) {
	port := loopbackTarget(t)
	e, _ := navEgress(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}})
	c := proxyClient(t, e)
	if code := status(t, c, "http://127.0.0.1:"+port+"/"); code != 200 {
		t.Fatalf("before: %d", code)
	}
	if err := e.configure(&contract.Egress{Allow: []string{"127.0.0.0/8"}, Navigation: policy(contract.NavigationRules{BlockedDomains: []string{"127.0.0.1"}})}); err != nil {
		t.Fatal(err)
	}
	c.CloseIdleConnections()
	if code := status(t, c, "http://127.0.0.1:"+port+"/"); code != http.StatusForbidden {
		t.Fatalf("after: %d", code)
	}
	// An invalid configuration changes nothing.
	for _, bad := range []*contract.Egress{nil, {Allow: []string{"nope"}}, {Navigation: policy(contract.NavigationRules{BlockedDomains: []string{"a b"}})}, {AllowedDomains: []string{"a/b"}}} {
		if err := e.configure(bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if code := status(t, c, "http://127.0.0.1:"+port+"/"); code != http.StatusForbidden {
		t.Fatalf("rules lost after a failed configure: %d", code)
	}
	if err := e.configure(&contract.Egress{}); err != nil {
		t.Fatal(err)
	}
	c.CloseIdleConnections()
	if code := status(t, c, "http://127.0.0.1:"+port+"/"); code != http.StatusForbidden {
		t.Fatalf("operator range survived its removal: %d", code)
	}
}

func TestReportURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:pw@Example.com/a?token=x#f": "https://example.com/a",
		"wss://h.test:8443/s?k=v":                 "wss://h.test:8443/s",
		"ftp://u:p@h/x?y":                         "ftp://h/x",
		"blob:https://a.test/uuid#x":              "blob:https://a.test/uuid",
	} {
		if got := reportURL(in); got != want {
			t.Errorf("reportURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func testState(t *testing.T, control string) *state {
	t.Helper()
	u, _ := url.Parse(control)
	return newState(config.Agent{ID: "s1", Token: "tok", Control: u}, t.TempDir())
}

func TestViolationsBatchDedupeCap(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]json.RawMessage
	fail := atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Path != "/internal/v1/sessions/s1/navigation-violations" {
			w.WriteHeader(401)
			return
		}
		if fail.Load() {
			w.WriteHeader(503)
			return
		}
		var b map[string]json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		bodies = append(bodies, b)
		mu.Unlock()
		w.WriteHeader(204)
	}))
	defer srv.Close()
	v := newViolations(testState(t, srv.URL), srv.URL+"/internal/v1/sessions/s1/navigation-violations")
	x := contract.NavigationViolation{At: time.Now(), Kind: "domain", Source: "proxy", Target: "a.test:443", Rule: "a.test"}
	v.add(x)
	v.add(x) // a pending duplicate is dropped silently
	long := x
	long.Target = strings.Repeat("é", 3000)
	v.add(long)
	fail.Store(true)
	if err := v.flush(context.Background()); err == nil {
		t.Fatal("flush hid a failed report")
	}
	fail.Store(false)
	if err := v.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(bodies) != 1 {
		t.Fatalf("posts %d", len(bodies))
	}
	var sent []contract.NavigationViolation
	_ = json.Unmarshal(bodies[0]["violations"], &sent)
	mu.Unlock()
	if len(sent) != 2 || len(sent[1].Target) > targetLimit || !strings.HasPrefix(sent[1].Target, "é") || strings.ToValidUTF8(sent[1].Target, "?") != sent[1].Target {
		t.Fatalf("sent %d, target %d bytes", len(sent), len(sent[1].Target))
	}
	for i := range violationLimit + 50 {
		y := x
		y.Target = "h" + string(rune('a'+i%26)) + strings.Repeat("x", i) + ":443"
		v.add(y)
	}
	if err := v.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	total, dropped := 0, int64(0)
	for _, b := range bodies {
		var s []contract.NavigationViolation
		var d int64
		_ = json.Unmarshal(b["violations"], &s)
		_ = json.Unmarshal(b["dropped"], &d)
		if len(s) > violationBatch {
			t.Fatalf("batch of %d", len(s))
		}
		total += len(s)
		dropped += d
	}
	if total != violationLimit || dropped != 52 {
		t.Fatalf("sent %d, dropped %d", total, dropped)
	}
	var nilV *violations
	nilV.add(x)
	if err := nilV.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// fakeCDP is a browser endpoint that records the calls it receives and lets
// the test send events.
type fakeCDP struct {
	t      *testing.T
	url    string
	mu     sync.Mutex
	calls  []cdpCall
	conn   *websocket.Conn
	ready  chan struct{}
	failOn map[string]string
	// dials counts connections; the first is conn, the rest (the
	// safe-action click watcher's) are extra.
	dials int
	extra []*websocket.Conn
	// shot is what Page.captureScreenshot returns (base64), when set.
	shot string
}

type cdpCall struct {
	Session string
	Method  string
	Params  map[string]any
}

func newFakeCDP(t *testing.T) *fakeCDP {
	f := &fakeCDP{t: t, ready: make(chan struct{}), failOn: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.dials++
		first := f.dials == 1
		f.mu.Unlock()
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		f.mu.Lock()
		if first {
			f.conn = c
		} else {
			f.extra = append(f.extra, c)
		}
		f.mu.Unlock()
		if first {
			close(f.ready)
		}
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
			f.mu.Lock()
			f.calls = append(f.calls, cdpCall{m.SessionID, m.Method, m.Params})
			msg := f.failOn[m.SessionID+" "+m.Method]
			shot := f.shot
			f.mu.Unlock()
			reply := map[string]any{"id": m.ID, "result": map[string]any{}}
			if m.Method == "Target.attachToTarget" {
				reply["result"] = map[string]any{"sessionId": "W-" + fmt.Sprint(m.Params["targetId"])}
			}
			if expr, _ := m.Params["expression"].(string); m.Method == "Runtime.evaluate" && strings.Contains(expr, "getBoundingClientRect") {
				// A field report of a page with no form fields.
				reply["result"] = map[string]any{"result": map[string]any{"value": `{"w":1280,"h":720,"x":0,"y":0,"t":1,"over":false,"c":true,"r":[]}`}}
			}
			if m.Method == "DOMSnapshot.captureSnapshot" {
				// A document with no closed shadow roots.
				reply["result"] = map[string]any{"documents": []any{map[string]any{"nodes": map[string]any{}}}, "strings": []string{}}
			}
			if m.Method == "Page.captureScreenshot" && shot != "" {
				reply["result"] = map[string]any{"data": shot}
			}
			if msg != "" {
				reply = map[string]any{"id": m.ID, "error": map[string]any{"code": -32000, "message": msg}}
			}
			if m.SessionID != "" {
				reply["sessionId"] = m.SessionID
			}
			out, _ := json.Marshal(reply)
			_ = c.Write(context.Background(), websocket.MessageText, out)
		}
	}))
	t.Cleanup(srv.Close)
	f.url = "ws" + strings.TrimPrefix(srv.URL, "http")
	return f
}

func (f *fakeCDP) send(session, method string, params any) {
	<-f.ready
	m := map[string]any{"method": method, "params": params}
	if session != "" {
		m["sessionId"] = session
	}
	b, _ := json.Marshal(m)
	f.mu.Lock()
	c := f.conn
	f.mu.Unlock()
	_ = c.Write(context.Background(), websocket.MessageText, b)
}

// sendExtra sends an event on the n-th extra connection (the click
// watcher's is the first).
func (f *fakeCDP) sendExtra(n int, session, method string, params any) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.mu.Lock()
		var c *websocket.Conn
		if len(f.extra) > n {
			c = f.extra[n]
		}
		f.mu.Unlock()
		if c != nil {
			b, _ := json.Marshal(map[string]any{"method": method, "params": params, "sessionId": session})
			_ = c.Write(context.Background(), websocket.MessageText, b)
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatal("no extra connection")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *fakeCDP) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeCDP) wait(session, method string) cdpCall {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		for _, c := range f.calls {
			if c.Session == session && c.Method == method {
				f.mu.Unlock()
				return c
			}
		}
		f.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatalf("no %s call on session %q; calls %+v", method, session, f.calls)
	return cdpCall{}
}

func TestApplyNavigationNothingToEnforce(t *testing.T) {
	for _, p := range []*contract.NavigationPolicy{nil, policy(contract.NavigationRules{AllowedDomains: []string{"a.test"}})} {
		// Host rules are the proxy's: no CDP connection is made.
		if err := applyNavigation(context.Background(), "ws://127.0.0.1:1/none", p); err != nil {
			t.Fatal(err)
		}
	}
	if err := applyNavigation(context.Background(), "ws://127.0.0.1:1/none", policy(contract.NavigationRules{BlockedURLs: []string{"https://a.test/x"}})); err == nil {
		t.Fatal("unreachable browser accepted")
	}
	if err := applyNavigation(context.Background(), "ws://127.0.0.1:1/none", policy(contract.NavigationRules{BlockedDomains: []string{"a b"}})); err == nil {
		t.Fatal("invalid policy accepted")
	}
}

func TestApplyNavigationIntercepts(t *testing.T) {
	f := newFakeCDP(t)
	f.failOn["S3 Fetch.enable"] = "Fetch domain unavailable"
	s := &sink{}
	lost := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := policy(contract.NavigationRules{BlockedURLs: []string{"https://*.test/private/*"}, Downloads: "block"})
	if err := applyNavigation(withNavHooks(ctx, navHooks{report: s.add, lost: func(err error) { lost <- err }}), f.url, p); err != nil {
		t.Fatal(err)
	}
	if c := f.wait("", "Browser.setDownloadBehavior"); c.Params["behavior"] != "deny" || c.Params["eventsEnabled"] != true {
		t.Fatalf("download behavior %+v", c.Params)
	}
	if c := f.wait("", "Target.setAutoAttach"); c.Params["waitForDebuggerOnStart"] != true || c.Params["flatten"] != true {
		t.Fatalf("auto-attach %+v", c.Params)
	}
	for i, kind := range []string{"page", "service_worker"} {
		session := []string{"S1", "S2"}[i]
		f.send("", "Target.attachedToTarget", map[string]any{"sessionId": session, "targetInfo": map[string]any{"targetId": "T" + session, "type": kind}, "waitingForDebugger": true})
		f.wait(session, "Fetch.enable")
		f.wait(session, "Target.setAutoAttach")
		f.wait(session, "Runtime.runIfWaitingForDebugger")
	}
	// A target that cannot be intercepted is closed, not resumed.
	f.send("", "Target.attachedToTarget", map[string]any{"sessionId": "S3", "targetInfo": map[string]any{"targetId": "T3", "type": "worker"}, "waitingForDebugger": true})
	if c := f.wait("", "Target.closeTarget"); c.Params["targetId"] != "T3" {
		t.Fatalf("closed %+v", c.Params)
	}
	f.send("S2", "Fetch.requestPaused", map[string]any{"requestId": "r1", "request": map[string]any{"url": "https://a.test/private/k?secret=1"}})
	f.send("S1", "Fetch.requestPaused", map[string]any{"requestId": "r2", "request": map[string]any{"url": "https://a.test/public"}})
	f.send("S1", "Fetch.requestPaused", map[string]any{"requestId": "r3", "request": map[string]any{"url": "data:text/html,hi"}})
	if c := f.wait("S2", "Fetch.failRequest"); c.Params["requestId"] != "r1" || c.Params["errorReason"] != "BlockedByClient" {
		t.Fatalf("fail %+v", c.Params)
	}
	f.wait("S1", "Fetch.continueRequest")
	f.send("", "Browser.downloadWillBegin", map[string]any{"guid": "g1", "url": "https://a.test/f.zip", "suggestedFilename": "f.zip"})
	if c := f.wait("", "Browser.cancelDownload"); c.Params["guid"] != "g1" {
		t.Fatalf("cancel %+v", c.Params)
	}
	time.Sleep(100 * time.Millisecond)
	f.mu.Lock()
	var resumedS3, continued int
	for _, c := range f.calls {
		if c.Session == "S3" && c.Method == "Runtime.runIfWaitingForDebugger" {
			resumedS3++
		}
		if c.Method == "Fetch.continueRequest" {
			continued++
		}
	}
	f.mu.Unlock()
	if resumedS3 != 0 || continued != 2 {
		t.Fatalf("resumed S3 %d times, continued %d", resumedS3, continued)
	}
	got := s.list()
	if len(got) != 2 || got[0].Kind != contract.ViolationURL || got[0].Source != contract.SourceBrowser || got[0].Target != "https://a.test/private/k" ||
		got[1].Kind != contract.ViolationDownload || got[1].Target != "f.zip" || got[1].Rule != "downloads" {
		t.Fatalf("violations %+v", got)
	}
	// The browser connection dropping while the session runs is reported.
	f.mu.Lock()
	_ = f.conn.CloseNow()
	f.mu.Unlock()
	select {
	case err := <-lost:
		if err == nil {
			t.Error("lost enforcement reported without a cause")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("lost enforcement not reported")
	}
}

func TestApplyNavigationMaxDownload(t *testing.T) {
	f := newFakeCDP(t)
	s := &sink{}
	ctx, cancel := context.WithCancel(context.Background())
	lost := atomic.Bool{}
	if err := applyNavigation(withNavHooks(ctx, navHooks{report: s.add, lost: func(error) { lost.Store(true) }}), f.url, policy(contract.NavigationRules{MaxDownloadBytes: 1000}, contract.NavigationRules{MaxDownloadBytes: 5000})); err != nil {
		t.Fatal(err)
	}
	if c := f.wait("", "Browser.setDownloadBehavior"); c.Params["behavior"] != "default" {
		t.Fatalf("behavior %+v", c.Params)
	}
	f.send("", "Browser.downloadWillBegin", map[string]any{"guid": "g1", "suggestedFilename": "small.bin"})
	f.send("", "Browser.downloadProgress", map[string]any{"guid": "g1", "totalBytes": 900, "receivedBytes": 900, "state": "inProgress"})
	f.send("", "Browser.downloadWillBegin", map[string]any{"guid": "g2", "suggestedFilename": "big.bin"})
	f.send("", "Browser.downloadProgress", map[string]any{"guid": "g2", "totalBytes": 0, "receivedBytes": 1001, "state": "inProgress"})
	f.send("", "Browser.downloadProgress", map[string]any{"guid": "g2", "totalBytes": 0, "receivedBytes": 2001, "state": "inProgress"})
	if c := f.wait("", "Browser.cancelDownload"); c.Params["guid"] != "g2" {
		t.Fatalf("cancel %+v", c.Params)
	}
	time.Sleep(100 * time.Millisecond)
	if got := s.list(); len(got) != 1 || got[0].Target != "big.bin" || got[0].Rule != "maxDownloadBytes" {
		t.Fatalf("violations %+v", got)
	}
	if f.count() != 2 {
		t.Fatalf("calls %+v", f.calls)
	}
	// Ending the session is not a lost policy.
	cancel()
	time.Sleep(100 * time.Millisecond)
	if lost.Load() {
		t.Fatal("cancel reported as lost enforcement")
	}
}

func TestCollectRefusesBlockedDownloads(t *testing.T) {
	var puts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			puts.Add(1)
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()
	st := testState(t, srv.URL)
	e, _ := newEgress(&contract.Egress{Navigation: policy(contract.NavigationRules{MaxDownloadBytes: 10})})
	st.egress = e
	st.violations = newViolations(st, "")
	if err := mkdownload(st, "small.txt", 10); err != nil {
		t.Fatal(err)
	}
	if err := mkdownload(st, "big.txt", 11); err != nil {
		t.Fatal(err)
	}
	if err := st.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if puts.Load() != 1 || exists(st, "big.txt") || !exists(st, "small.txt") {
		t.Fatalf("puts %d, big kept %v", puts.Load(), exists(st, "big.txt"))
	}
	_ = mkdownload(st, "big.txt", 12)
	_ = st.collect(context.Background())
	if st.violations.queued != 1 {
		t.Fatalf("queued %d violations, want the file reported once", st.violations.queued)
	}
	_ = e.configure(&contract.Egress{Navigation: policy(contract.NavigationRules{Downloads: "block"})})
	_ = mkdownload(st, "other.txt", 1)
	_ = st.collect(context.Background())
	if puts.Load() != 1 || exists(st, "other.txt") {
		t.Fatal("blocked download was collected")
	}
}

func mkdownload(st *state, name string, size int) error {
	if err := os.MkdirAll(st.downloads, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(st.downloads, name), []byte(strings.Repeat("x", size)), 0o600)
}

func exists(st *state, name string) bool {
	_, err := os.Stat(filepath.Join(st.downloads, name))
	return err == nil
}

// connect opens a CONNECT tunnel through the proxy and returns the status
// line and the connection.
func connect(t *testing.T, proxy, target string) (string, net.Conn) {
	t.Helper()
	c, err := net.DialTimeout("tcp", proxy, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatalf("%s: %v", target, err)
	}
	_ = c.SetDeadline(time.Time{})
	return strings.TrimSpace(line), c
}

// WebSockets reach the proxy as CONNECT host:port, like https: a blocked
// whole host is refused for every tunnel to it.
func TestEgressTunnelBlocksWholeHostsForEveryScheme(t *testing.T) {
	port := loopbackTarget(t)
	e, s := navEgress(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}, Navigation: policy(contract.NavigationRules{BlockedURLs: []string{"https://evil.test/*", "*://other.test/*", "https://evil.test/only/this"}})})
	e.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	srv := httptest.NewServer(e)
	defer srv.Close()
	proxy := strings.TrimPrefix(srv.URL, "http://")
	for _, target := range []string{"evil.test:443", "evil.test:80", "evil.test:" + port, "other.test:" + port} {
		if line, _ := connect(t, proxy, target); !strings.Contains(line, " 403") {
			t.Errorf("%s: %s, want 403", target, line)
		}
	}
	if line, _ := connect(t, proxy, "good.test:"+port); !strings.Contains(line, " 200") {
		t.Errorf("good.test: %s", line)
	}
	if got := s.list(); len(got) != 4 || got[0].Rule != "https://evil.test/*" || got[3].Rule != "*://other.test/*" {
		t.Fatalf("violations %+v", got)
	}
}

// A tunnel opened under a warm sandbox's rules must not outlive them.
func TestEgressConfigureClosesOpenTunnels(t *testing.T) {
	port := loopbackTarget(t)
	e, _ := navEgress(t, &contract.Egress{Allow: []string{"127.0.0.0/8"}})
	srv := httptest.NewServer(e)
	defer srv.Close()
	line, c := connect(t, strings.TrimPrefix(srv.URL, "http://"), "127.0.0.1:"+port)
	if !strings.Contains(line, " 200") {
		t.Fatal(line)
	}
	if err := e.configure(&contract.Egress{Allow: []string{"127.0.0.0/8"}, Navigation: policy(contract.NavigationRules{BlockedDomains: []string{"127.0.0.1"}})}); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	for {
		_, err := c.Read(buf)
		if err == nil {
			continue
		}
		if ne := net.Error(nil); errors.As(err, &ne) && ne.Timeout() {
			t.Fatal("the tunnel stayed open after configure")
		}
		break
	}
	e.liveMu.Lock()
	n := len(e.live)
	e.liveMu.Unlock()
	if n != 0 {
		t.Fatalf("%d connections still tracked", n)
	}
}
