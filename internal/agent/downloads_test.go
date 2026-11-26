// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/navpolicy"
	"github.com/coder/websocket"
)

// fakeChromium answers every CDP command and records Browser.setDownloadBehavior calls.
type fakeChromium struct {
	mu    sync.Mutex
	calls []map[string]any
	// delay holds the reply to the next setDownloadBehavior; drop closes the
	// connection instead of replying to it. Each applies once.
	delay time.Duration
	drop  bool
}

func (f *fakeChromium) behaviors() []any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]any, len(f.calls))
	for i, c := range f.calls {
		out[i] = c["behavior"]
	}
	return out
}

func (f *fakeChromium) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeChromium) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow() //nolint:errcheck // test
	for {
		_, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var msg struct {
			ID     int            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(data, &msg) != nil {
			return
		}
		if msg.Method == "Browser.setDownloadBehavior" {
			f.mu.Lock()
			drop, delay := f.drop, f.delay
			f.drop, f.delay = false, 0
			if !drop {
				f.calls = append(f.calls, msg.Params)
			}
			f.mu.Unlock()
			if drop {
				return
			}
			time.Sleep(delay)
		}
		reply, _ := json.Marshal(map[string]any{"id": msg.ID, "result": map[string]any{}})
		if conn.Write(r.Context(), websocket.MessageText, reply) != nil {
			return
		}
	}
}

func waitCalls(t *testing.T, f *fakeChromium, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for f.count() < want {
		if time.Now().After(deadline) {
			t.Fatalf("setDownloadBehavior called %d times, want %d", f.count(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func startGuard(t *testing.T) (*downloadGuard, *fakeChromium, string) {
	t.Helper()
	fake := &fakeChromium{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	endpoint := "ws" + strings.TrimPrefix(srv.URL, "http")
	g := newDownloadGuard("/tmp/openbase-x/downloads", slog.New(slog.DiscardHandler))
	g.settle = 10 * time.Millisecond
	g.backoff = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := g.start(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	return g, fake, endpoint
}

func TestDownloadGuardAppliesAllowAtStart(t *testing.T) {
	_, fake, _ := startGuard(t)
	if fake.count() != 1 {
		t.Fatalf("calls %d", fake.count())
	}
	got := fake.calls[0]
	if got["behavior"] != "allow" || got["downloadPath"] != "/tmp/openbase-x/downloads" {
		t.Fatalf("params %v", got)
	}
}

func TestDownloadGuardRestoresAfterLastClient(t *testing.T) {
	g, fake, _ := startGuard(t)
	g.opened()
	g.opened()
	g.closed()
	time.Sleep(80 * time.Millisecond)
	if fake.count() != 1 {
		t.Fatal("re-applied while a client was still connected")
	}
	g.closed()
	waitCalls(t, fake, 3) // once after the settle delay, once more after a slow teardown
}

func TestDownloadGuardSkipsWhenAClientReturns(t *testing.T) {
	g, fake, _ := startGuard(t)
	g.opened()
	g.closed()
	g.opened() // a new client arrives before the settle delay ends
	time.Sleep(80 * time.Millisecond)
	if fake.count() != 1 {
		t.Fatalf("re-applied over a connected client (%d calls)", fake.count())
	}
}

// cdpThroughProxy connects a CDP client through the agent proxy and sends one command.
func cdpThroughProxy(t *testing.T, g *downloadGuard, endpoint, command string) {
	t.Helper()
	a := &api{downloads: g}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.proxy(w, r, endpoint, nil)
	}))
	defer front.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(front.URL, "http"), nil) //nolint:bodyclose // test
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Write(ctx, websocket.MessageText, []byte(command)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := client.Read(ctx); err != nil {
		t.Fatal(err)
	}
	_ = client.Close(websocket.StatusNormalClosure, "")
}

func TestProxyRestoresAllowAfterClientDefault(t *testing.T) {
	g, fake, endpoint := startGuard(t)
	cdpThroughProxy(t, g, endpoint, `{"id":7,"method":"Browser.setDownloadBehavior","params":{"behavior":"default"}}`)
	waitCalls(t, fake, 4) // start, the client's own call, then two restores
	if got := fake.behaviors(); got[3] != "allow" {
		t.Fatalf("behaviors %v", got)
	}
}

func TestProxyKeepsAClientDeny(t *testing.T) {
	g, fake, endpoint := startGuard(t)
	cdpThroughProxy(t, g, endpoint, `{"id":7,"method":"Browser.setDownloadBehavior","params":{"behavior":"deny"}}`)
	waitCalls(t, fake, 4)
	for _, b := range fake.behaviors()[1:] {
		if b != "deny" {
			t.Fatalf("an explicit deny was overridden: %v", fake.behaviors())
		}
	}
}

func TestDownloadGuardSurvivesASlowReply(t *testing.T) {
	g, fake, _ := startGuard(t)
	fake.mu.Lock()
	fake.delay = 2500 * time.Millisecond // longer than the old 2 s command timeout
	fake.mu.Unlock()
	if err := g.apply(false, 0); err != nil {
		t.Fatal(err)
	}
	if err := g.apply(false, 0); err != nil {
		t.Fatalf("guard unusable after a slow reply: %v", err)
	}
	if fake.count() != 3 {
		t.Fatalf("calls %d", fake.count())
	}
}

func TestDownloadGuardRedialsAfterALostConnection(t *testing.T) {
	g, fake, _ := startGuard(t)
	fake.mu.Lock()
	fake.drop = true
	fake.mu.Unlock()
	if err := g.apply(false, 0); err != nil {
		t.Fatalf("guard did not reconnect: %v", err)
	}
	if fake.count() != 2 {
		t.Fatalf("calls %d", fake.count())
	}
}

func TestDownloadGuardHandsBackAnAbandonedSession(t *testing.T) {
	g, fake, _ := startGuard(t)
	g.abandonAfter = 150 * time.Millisecond
	g.opened()
	g.closed()
	waitCalls(t, fake, 4) // start, two restores, then the hand-back
	if got := fake.behaviors(); got[3] != "default" {
		t.Fatalf("behaviors %v", got)
	}
	g.opened() // a client returns
	waitCalls(t, fake, 5)
	if got := fake.behaviors(); got[4] != "allow" {
		t.Fatalf("behaviors %v", got)
	}
}

func TestDownloadGuardDeniesAtTheSessionCap(t *testing.T) {
	g, fake, _ := startGuard(t)
	g.limit()
	g.opened()
	g.closed()
	waitCalls(t, fake, 4)
	for _, b := range fake.behaviors()[1:] {
		if b != "deny" {
			t.Fatalf("behaviors %v", fake.behaviors())
		}
	}
}

func TestCollectStopsAtTheSessionCap(t *testing.T) {
	var puts, limits int
	var mu sync.Mutex
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		puts++
		mu.Unlock()
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer control.Close()
	u, _ := url.Parse(control.URL)
	st := newState(config.Agent{ID: "s1", Token: "t", Control: u}, t.TempDir())
	st.onDownloadLimit = func() { limits++ }
	if err := os.MkdirAll(st.downloads, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(st.downloads, "f.bin"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := st.collect(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if puts != 1 || limits != 1 {
		t.Fatalf("puts %d limits %d; a refused file must not be resent", puts, limits)
	}
}

// proxyReply sends one command through the agent proxy and returns the reply.
func proxyReply(t *testing.T, a *api, endpoint, command string) []byte {
	t.Helper()
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.proxy(w, r, endpoint, nil)
	}))
	defer front.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(front.URL, "http"), nil) //nolint:bodyclose // test
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseNow() //nolint:errcheck // test
	if err := client.Write(ctx, websocket.MessageText, []byte(command)); err != nil {
		t.Fatal(err)
	}
	_, reply, err := client.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

// A deny the guard cannot see (padded past the old 4 KiB sniffing window, or
// a method name written with escapes) must still be kept.
func TestProxyKeepsAPaddedOrEscapedDeny(t *testing.T) {
	for _, cmd := range []string{
		`{"id":7,` + strings.Repeat(" ", 8<<10) + `"method":"Browser.setDownloadBehavior","params":{"behavior":"deny"}}`,
		`{"id":7,"method":"Browser.s\u0065tDownloadBehavior","params":{"behavior":"deny"}}`,
		`{"id":7,"method":"Browser.setDownloadBehavior","params":{"behavior":"deny","pad":"` + strings.Repeat("p", 8<<10) + `"}}`,
	} {
		g, fake, endpoint := startGuard(t)
		cdpThroughProxy(t, g, endpoint, cmd)
		waitCalls(t, fake, 4)
		for _, b := range fake.behaviors()[1:] {
			if b != "deny" {
				t.Fatalf("%.40q: an explicit deny was overridden: %v", cmd, fake.behaviors())
			}
		}
	}
}

// A session capped by maxDownloadBytes, with no egress proxy rules that need
// the filter, still has a client's downloads pointed at the collected folder.
func TestProxyPointsCappedDownloadsAtTheCollectedFolder(t *testing.T) {
	g, fake, endpoint := startGuard(t)
	st := &state{downloads: "/tmp/openbase-x/downloads", egress: &egress{}}
	f, err := navpolicy.NewCDPFilter(&contract.NavigationPolicy{Layers: []contract.NavigationRules{{MaxDownloadBytes: 1 << 20}}})
	if err != nil {
		t.Fatal(err)
	}
	st.egress.rules.Store(&egressRules{filter: f})
	a := &api{downloads: g, state: st}
	proxyReply(t, a, endpoint, `{"id":7,`+strings.Repeat(" ", 8<<10)+`"method":"Browser.s\u0065tDownloadBehavior","params":{"behavior":"allow","downloadPath":"/elsewhere"}}`)
	waitCalls(t, fake, 2)
	fake.mu.Lock()
	got := fake.calls[1]
	fake.mu.Unlock()
	if got["behavior"] != "allow" || got["downloadPath"] != "/tmp/openbase-x/downloads" {
		t.Fatalf("client call reached Chromium as %v", got)
	}
}

// The chrome: page rule and the refused methods hold in every session, also
// one without an egress proxy.
func TestProxyFiltersWithoutEgress(t *testing.T) {
	_, _, endpoint := startGuard(t)
	for _, a := range []*api{{}, {state: &state{}}} {
		for _, cmd := range []string{
			"{\"id\":7,\"method\":\"Target.createTarget\",\"params\":{\"url\":\"chr\\tome://version\"}}",
			`{"id":7,"method":"Target.exposeDevToolsProtocol","params":{"targetId":"T"}}`,
		} {
			if reply := proxyReply(t, a, endpoint, cmd); !strings.Contains(string(reply), `"error"`) {
				t.Errorf("%s: reply %s", cmd, reply)
			}
		}
		if reply := proxyReply(t, a, endpoint, `{"id":8,"method":"Browser.getVersion"}`); !strings.Contains(string(reply), `"result"`) {
			t.Errorf("getVersion: reply %s", reply)
		}
	}
}
