// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"

	"github.com/afterfault/openbase/internal/tunnel"
)

// siteFixture serves the kinds of pages a real agent ran into: a site that
// rate limits the first loads, one that always does, a bot check, a sign-in
// wall and a news page with page chrome, nested layout tables and links.
type siteFixture struct {
	srv                  *httptest.Server
	port                 int
	flaky, limited, slow atomic.Int64
}

func newSiteFixture(t *testing.T) *siteFixture {
	t.Helper()
	fx := &siteFixture{}
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, status int, title, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, "<!doctype html><html lang=en><head><meta charset=utf-8><title>%s</title></head><body>%s</body></html>", title, body)
	}
	busy := "<p>Sorry, we're not able to serve your requests this quickly.</p>"
	// 503 with Retry-After for the first two loads, like news.ycombinator.com
	// for a fresh browser.
	mux.HandleFunc("GET /flaky", func(w http.ResponseWriter, _ *http.Request) {
		if fx.flaky.Add(1) <= 2 {
			w.Header().Set("Retry-After", "1")
			page(w, 503, "Hacker News", busy)
			return
		}
		page(w, 200, "Flaky ok", "<h1>Front page</h1>")
	})
	mux.HandleFunc("GET /limited", func(w http.ResponseWriter, _ *http.Request) {
		fx.limited.Add(1)
		w.Header().Set("Retry-After", "1")
		page(w, 429, "Too Many Requests", busy)
	})
	// 503 once, reached by a click.
	mux.HandleFunc("GET /item", func(w http.ResponseWriter, _ *http.Request) {
		if fx.slow.Add(1) == 1 {
			page(w, 503, "Hacker News", busy)
			return
		}
		page(w, 200, "Item", "<h1>Item page</h1>")
	})
	mux.HandleFunc("GET /cf", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("cf-mitigated", "challenge")
		w.Header().Set("Server", "cloudflare")
		page(w, 403, "Just a moment...", "<p>Verifying you are human. This may take a few seconds.</p>")
	})
	// Error statuses with no body, which Chromium will not render.
	mux.HandleFunc("GET /gone", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(404)
	})
	mux.HandleFunc("GET /auth", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="admin"`)
		w.WriteHeader(401)
	})
	mux.HandleFunc("GET /private", func(w http.ResponseWriter, _ *http.Request) {
		page(w, 401, "Sign in required", "<p>Please sign in.</p>")
	})
	mux.HandleFunc("GET /news", func(w http.ResponseWriter, _ *http.Request) {
		page(w, 200, "News fixture", `<header><nav><a href="/news">Home</a> | <a href="/past">Past</a></nav></header>
<main><h1>Top stories</h1>
<table id=layout><tr><td><table>
<tr class=athing><td>1.</td><td><a href="https://story.test/one">Story one</a> (story.test)</td></tr>
<tr><td></td><td>120 points by alice</td></tr>
<tr class=athing><td>2.</td><td><a href="/item">Story two</a></td></tr>
</table></td></tr></table>
<table><tr><th>Rank</th><th>Points</th></tr><tr><td>1</td><td>120</td></tr><tr><td>2</td><td>80</td></tr></table>
</main><footer>Footer guidelines and legal</footer>`)
	})
	mux.HandleFunc("GET /late", func(w http.ResponseWriter, _ *http.Request) {
		page(w, 200, "Loading", `<p>late</p><script>setTimeout(() => { document.title = "Late title" }, 300)</script>`)
	})
	// A page that never goes network idle: it keeps a long poll open, as
	// analytics and live-update scripts do.
	quit := make(chan struct{})
	mux.HandleFunc("GET /poll", func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-quit:
		}
	})
	mux.HandleFunc("GET /busy", func(w http.ResponseWriter, _ *http.Request) {
		page(w, 200, "Busy", `<main><h1>Docs</h1><p>Reference text.</p></main><script>const poll = () => fetch("/poll").finally(poll); poll();</script>`)
	})
	fx.srv = httptest.NewServer(mux)
	t.Cleanup(fx.srv.Close)
	t.Cleanup(func() { close(quit) })
	_, p, _ := net.SplitHostPort(fx.srv.Listener.Addr().String())
	fx.port, _ = strconv.Atoi(p)
	return fx
}

// TestAgentDogfood plays the failures an agent hit using OpenBase over MCP:
// every load says what it really got, a rate limit is waited out, baselines
// refuse error pages, crashes are explained, and pages read well.
func TestAgentDogfood(t *testing.T) {
	lc := net.ListenConfig{}
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBASE_INBOX_SMTP_ADDR", ln.Addr().String())
	_ = ln.Close()
	f := newStack(t)
	fx := newSiteFixture(t)
	a := connectHTTP(t, f, f.key)

	tctx, stopTunnel := context.WithCancel(t.Context())
	tunnelDone := make(chan error, 1)
	go func() {
		tunnelDone <- tunnel.Run(tctx, tunnel.ClientOptions{BaseURL: f.base, APIKey: f.key, Port: fx.port, Out: &syncWriter{w: new(strings.Builder)}})
	}()
	t.Cleanup(func() {
		stopTunnel()
		if err := <-tunnelDone; err != nil && !errors.Is(err, context.Canceled) {
			t.Logf("tunnel: %v", err)
		}
	})
	created, _ := a.call("session_create", nil)
	sid := sessionPattern.FindStringSubmatch(created)[1]
	t.Run("session_create leaves out the signed live view link", func(t *testing.T) {
		if strings.Contains(created, "signingKey") || !strings.Contains(created, "live_view") {
			t.Fatalf("session_create: %s", created)
		}
	})
	deadline := time.Now().Add(20 * time.Second)
	for {
		list, _ := a.call("tunnels_list", nil)
		if strings.Contains(list, fmt.Sprintf("port %d", fx.port)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tunnel never registered: %s", list)
		}
		time.Sleep(200 * time.Millisecond)
	}
	a.call("tunnel_attach", nil)
	site := fmt.Sprintf("http://localhost:%d", fx.port)

	t.Run("instructions and inbox say what the inbox is", func(t *testing.T) {
		ins := a.cs.InitializeResult().Instructions
		if strings.Contains(ins, "real address") || !strings.Contains(ins, "test address under inbox.openbase.test") {
			t.Fatalf("instructions: %s", ins)
		}
		tools, err := a.cs.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range tools.Tools {
			if tool.Name == "inbox_create" && strings.Contains(tool.Description, "real mail") {
				t.Fatalf("inbox_create: %s", tool.Description)
			}
		}
	})

	t.Run("navigate waits out a 503 with Retry-After", func(t *testing.T) {
		out, _ := a.call("navigate", map[string]any{"url": site + "/flaky"})
		if !strings.Contains(out, "document: HTTP 200, verdict ok (3 tries") || !strings.Contains(out, "Flaky ok") || fx.flaky.Load() != 3 {
			t.Fatalf("navigate: %s (loads %d)", out, fx.flaky.Load())
		}
	})

	t.Run("navigate reports a lasting rate limit", func(t *testing.T) {
		start := time.Now()
		out, _ := a.call("navigate", map[string]any{"url": site + "/limited"})
		if !strings.Contains(out, "document: HTTP 429, verdict rate_limited (3 tries") || fx.limited.Load() != 3 || time.Since(start) > 25*time.Second {
			t.Fatalf("navigate: %s (loads %d, %s)", out, fx.limited.Load(), time.Since(start))
		}
		out, _ = a.call("navigate", map[string]any{"url": site + "/limited", "noRetry": true})
		if !strings.Contains(out, "verdict rate_limited") || strings.Contains(out, "tries") || fx.limited.Load() != 4 {
			t.Fatalf("noRetry: %s (loads %d)", out, fx.limited.Load())
		}
	})

	t.Run("challenge and sign-in verdicts", func(t *testing.T) {
		out, _ := a.call("navigate", map[string]any{"url": site + "/cf"})
		if !strings.Contains(out, "document: HTTP 403, verdict challenge") || !strings.Contains(out, "handoff") {
			t.Fatalf("challenge: %s", out)
		}
		out, _ = a.call("navigate", map[string]any{"url": site + "/private"})
		if !strings.Contains(out, "document: HTTP 401, verdict login_wall") {
			t.Fatalf("login wall: %s", out)
		}
	})

	t.Run("an empty error response gets a verdict, not a failure", func(t *testing.T) {
		out, _ := a.call("navigate", map[string]any{"url": site + "/gone"})
		if !strings.Contains(out, "document: HTTP 404, verdict http_error") {
			t.Fatalf("404: %s", out)
		}
		out, _ = a.call("navigate", map[string]any{"url": site + "/auth"})
		if !strings.Contains(out, "document: HTTP 401, verdict login_wall") {
			t.Fatalf("401: %s", out)
		}
		msg := a.fail("visual_baseline_save", map[string]any{"name": "gone", "url": site + "/gone"})
		if !strings.Contains(msg, "not saved as a baseline: document: HTTP 404") {
			t.Fatalf("baseline: %s", msg)
		}
	})

	t.Run("visual_baseline_save refuses an error page", func(t *testing.T) {
		msg := a.fail("visual_baseline_save", map[string]any{"name": "dogfood", "url": site + "/cf"})
		if !strings.Contains(msg, "not saved as a baseline") || !strings.Contains(msg, "force: true") {
			t.Fatalf("refusal: %s", msg)
		}
		saved, _ := a.call("visual_baseline_save", map[string]any{"name": "dogfood", "url": site + "/cf", "force": true})
		if !strings.Contains(saved, "1 shot(s)") || strings.Contains(saved, "token=") {
			t.Fatalf("forced save: %s", saved)
		}
		saved, _ = a.call("visual_baseline_save", map[string]any{"name": "dogfood", "url": site + "/news"})
		if !strings.Contains(saved, "page@desktop") {
			t.Fatalf("good page: %s", saved)
		}
	})

	t.Run("click reports and retries the page it opened", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": site + "/news"})
		snap, _ := a.call("snapshot", nil)
		out, _ := a.call("click", map[string]any{"ref": refOf(t, snap, "link", "Story two")})
		if !strings.Contains(out, "document: HTTP 200, verdict ok (2 tries") || !strings.Contains(out, "Item") {
			t.Fatalf("click: %s", out)
		}
	})

	t.Run("snapshot shows link targets", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": site + "/news"})
		snap, _ := a.call("snapshot", nil)
		if !regexp.MustCompile(`link "Story one" \[ref=e\d+\] -> story\.test/one`).MatchString(snap) {
			t.Fatalf("snapshot: %s", snap)
		}
	})

	t.Run("extract reads the main content and keeps rows", func(t *testing.T) {
		md, _ := a.call("extract", nil)
		for _, want := range []string{"1. [Story one](https://story.test/one) (story.test)", "| 1 | 120 |", "| Rank | Points |"} {
			if !strings.Contains(md, want) {
				t.Errorf("markdown lacks %q:\n%s", want, md)
			}
		}
		if strings.Contains(md, "Footer guidelines") || strings.Contains(md, "Past") {
			t.Errorf("markdown has page chrome:\n%s", md)
		}
		text, _ := a.call("extract", map[string]any{"format": "text"})
		if strings.Contains(text, "Footer guidelines") || !strings.Contains(text, "Story one") {
			t.Errorf("text:\n%s", text)
		}
		full, _ := a.call("extract", map[string]any{"mode": "full"})
		if !strings.Contains(full, "Footer guidelines") {
			t.Errorf("full mode leaves out the footer:\n%s", full)
		}
	})

	t.Run("network_requests defaults to the current page", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": site + "/private"})
		a.call("navigate", map[string]any{"url": site + "/news"})
		out, _ := a.call("network_requests", nil)
		if strings.Contains(out, "/private") || !strings.Contains(out, "/news") || !strings.Contains(out, "since the last navigation") {
			t.Fatalf("default: %s", out)
		}
		all, _ := a.call("network_requests", map[string]any{"since": "all", "type": "Document", "status": ">=400"})
		if !strings.Contains(all, "/private") || strings.Contains(all, " 200 ") {
			t.Fatalf("filtered: %s", all)
		}
	})

	t.Run("check_page leaves the tab where it was", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": site + "/news"})
		report, _ := a.call("check_page", map[string]any{"url": site + "/flaky", "viewports": []string{"mobile"}, "screenshots": false})
		if !strings.Contains(report, "mobile") {
			t.Fatalf("check_page: %s", report)
		}
		tabs, _ := a.call("tabs", nil)
		if !strings.Contains(tabs, site+"/news") || strings.Contains(tabs, "/flaky") {
			t.Fatalf("check_page moved the agent's tab: %s", tabs)
		}
	})

	t.Run("tabs show current titles", func(t *testing.T) {
		opened, _ := a.call("tabs", map[string]any{"action": "open", "url": site + "/late"})
		m := regexp.MustCompile(`\bt\d+\b`).FindAllString(opened, -1)
		if len(m) == 0 {
			t.Fatalf("tabs open: %s", opened)
		}
		time.Sleep(1500 * time.Millisecond)
		tabs, _ := a.call("tabs", nil)
		if !strings.Contains(tabs, "Late title") {
			t.Fatalf("tabs: %s", tabs)
		}
		a.call("tabs", map[string]any{"action": "close", "tab": m[0]})
		a.call("tabs", map[string]any{"action": "switch", "tab": "t1"})
	})

	t.Run("record_flow waits a number of ms", func(t *testing.T) {
		out, _ := a.call("record_flow", map[string]any{"gif": false, "steps": []map[string]any{
			{"action": "navigate", "url": site + "/news"},
			{"action": "wait", "ms": 300},
		}})
		if !strings.Contains(out, "flow.mp4") {
			t.Fatalf("record_flow: %s", out)
		}
	})

	t.Run("current session and run are per connection", func(t *testing.T) {
		b := connectHTTP(t, f, f.key)
		other, _ := b.call("session_create", nil)
		oid := sessionPattern.FindStringSubmatch(other)[1]
		b.call("navigate", map[string]any{"url": site + "/private"})
		a.call("navigate", map[string]any{"url": site + "/news"})
		if got, _ := b.call("tabs", nil); !strings.Contains(got, "/private") || strings.Contains(got, "/news") {
			t.Fatalf("connection b drives another browser: %s", got)
		}
		if got, _ := a.call("tabs", nil); !strings.Contains(got, "/news") || strings.Contains(got, "/private") {
			t.Fatalf("connection a drives another browser: %s", got)
		}
		b.call("session_release", map[string]any{"sessionId": oid})
		// On one connection, a second session_create says the first one
		// stays up and calls move.
		second, _ := a.call("session_create", nil)
		if !strings.Contains(second, "session "+sid+" was current before") {
			t.Fatalf("second session_create: %s", second)
		}
		nid := sessionPattern.FindStringSubmatch(second)[1]
		a.call("session_release", map[string]any{"sessionId": nid})
		a.call("session_use", map[string]any{"sessionId": sid})
	})

	t.Run("evaluate off names the tools to use", func(t *testing.T) {
		msg := a.fail("evaluate", map[string]any{"expression": "document.links.length"})
		if !strings.Contains(msg, "link URLs use snapshot") || !strings.Contains(msg, "for text use extract") {
			t.Fatalf("evaluate: %s", msg)
		}
	})

	t.Run("wait_for networkIdle on a busy page is not an error", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": site + "/busy"})
		out, _ := a.call("wait_for", map[string]any{"networkIdle": true, "timeoutMs": 2000})
		if !strings.Contains(out, "network not idle after 2s (") || !strings.Contains(out, "the page's DOM is loaded") {
			t.Fatalf("soft wait: %s", out)
		}
		if msg := a.fail("wait_for", map[string]any{"networkIdle": true, "timeoutMs": 1000, "strict": true}); !strings.Contains(msg, "timed out after 1s") {
			t.Fatalf("strict wait: %s", msg)
		}
	})

	t.Run("snapshot takes a selector", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": site + "/news"})
		snap, _ := a.call("snapshot", map[string]any{"selector": "main"})
		if !strings.Contains(snap, "Story one") || strings.Contains(snap, "Past") {
			t.Fatalf("snapshot of main: %s", snap)
		}
	})

	t.Run("a selector that matches nothing lists ones that do", func(t *testing.T) {
		msg := a.fail("extract", map[string]any{"selector": "#article-body"})
		if !strings.Contains(msg, "selectors that match on this page: main,") || !strings.Contains(msg, "leave out selector to read the page's main content") {
			t.Fatalf("extract: %s", msg)
		}
		msg = a.fail("click", map[string]any{"selector": ".no-such-button"})
		if !strings.Contains(msg, "selectors that match on this page: main,") || !strings.Contains(msg, "nav") {
			t.Fatalf("click: %s", msg)
		}
	})

	t.Run("a renderer crash is reported and the tab reloaded", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": site + "/news"})
		// Kill the renderer the way an out-of-memory kill does, over the
		// session's own CDP endpoint.
		var bv browser
		f.json(t.Context(), "GET", "/v1/sessions/"+sid, f.key, "").expect(t, 200, &bv)
		c := dial(t, bv.ConnectURL)
		var targets struct {
			TargetInfos []struct{ TargetID, Type, URL string }
		}
		cdp(t, c, "Target.getTargets", map[string]any{}, "", &targets)
		var page string
		for _, ti := range targets.TargetInfos {
			if ti.Type == "page" && strings.HasSuffix(ti.URL, "/news") {
				page = ti.TargetID
			}
		}
		if page == "" {
			t.Fatalf("no /news page target in %+v", targets.TargetInfos)
		}
		var attached struct{ SessionID string }
		cdp(t, c, "Target.attachToTarget", map[string]any{"targetId": page, "flatten": true}, "", &attached)
		// Page.crash never answers: the renderer is gone.
		if err := wsjson.Write(t.Context(), c, map[string]any{"id": 2, "method": "Page.crash", "sessionId": attached.SessionID}); err != nil {
			t.Fatal(err)
		}
		var out string
		deadline := time.Now().Add(15 * time.Second)
		for !strings.Contains(out, "reloaded") && time.Now().Before(deadline) {
			res := a.result("snapshot", nil)
			out, _ = text(res)
			time.Sleep(300 * time.Millisecond)
		}
		if !strings.Contains(out, "the page in tab t1 crashed") || !strings.Contains(out, "reloaded "+site+"/news") {
			t.Fatalf("after a crash: %s", out)
		}
		if snap, _ := a.call("snapshot", nil); !strings.Contains(snap, "Story one") || strings.Contains(snap, "crashed") {
			t.Fatalf("after the reload: %s", snap)
		}
	})

	t.Run("a dead sandbox is explained with its tabs", func(t *testing.T) {
		a.call("navigate", map[string]any{"url": site + "/news"})
		if out, err := exec.Command("docker", "kill", "openbase-session-"+sid).CombinedOutput(); err != nil {
			t.Fatalf("docker kill: %v %s", err, out)
		}
		var msg string
		deadline := time.Now().Add(60 * time.Second)
		for !strings.Contains(msg, "not RUNNING") && time.Now().Before(deadline) {
			res := a.result("snapshot", nil)
			msg, _ = text(res)
			time.Sleep(500 * time.Millisecond)
		}
		if !strings.Contains(msg, "not RUNNING") || !strings.Contains(msg, "its open tabs were: "+site+"/news") || !strings.Contains(msg, "session_create") {
			t.Fatalf("after the sandbox died: %s", msg)
		}
		t.Logf("dead sandbox message: %s", msg)
	})
}
