// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/tunnel"
)

// fixture is the developer's app the agent tests through a tunnel.
type fixture struct {
	srv      *httptest.Server
	port     int
	smtpAddr string
	color    atomic.Value
}

func newFixture(t *testing.T, smtpAddr string) *fixture {
	t.Helper()
	fx := &fixture{smtpAddr: smtpAddr}
	fx.color.Store("#2a6df4")
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, title, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, "<!doctype html><html lang=en><head><meta charset=utf-8><meta name=viewport content=\"width=device-width\"><title>%s</title><style>body{margin:0;padding:24px;font:16px sans-serif;background:#fff;color:#111}</style></head><body>%s</body></html>", title, body)
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		page(w, "Fixture home", fmt.Sprintf("<h1>Fixture home</h1><div style=\"width:300px;height:160px;background:%s\"></div><p><a href=\"/signup\">Sign up</a></p>", fx.color.Load()))
	})
	mux.HandleFunc("GET /signup", func(w http.ResponseWriter, _ *http.Request) {
		page(w, "Sign up", "<h1>Create an account</h1><form method=post action=/signup><label for=email>Email</label> <input id=email name=email type=email> <label for=pw>Password</label> <input id=pw name=pw type=password> <button type=submit>Create account</button></form>")
	})
	mux.HandleFunc("POST /signup", func(w http.ResponseWriter, r *http.Request) {
		to := r.FormValue("email")
		link := fmt.Sprintf("http://localhost:%d/verify?token=tok-%d", fx.port, time.Now().UnixNano())
		msg := "From: Fixture <noreply@fixture.test>\r\nTo: " + to + "\r\nSubject: Verify your email\r\nContent-Type: text/plain\r\n\r\nWelcome! Confirm your address: " + link + "\r\n"
		if err := smtp.SendMail(fx.smtpAddr, nil, "noreply@fixture.test", []string{to}, []byte(msg)); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		page(w, "Check your email", "<h1>Check your email</h1>")
	})
	mux.HandleFunc("GET /verify", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Query().Get("token"), "tok-") {
			http.Error(w, "bad token", 400)
			return
		}
		page(w, "Verified", "<h1>Email verified</h1>")
	})
	fx.srv = httptest.NewServer(mux)
	t.Cleanup(fx.srv.Close)
	_, p, _ := net.SplitHostPort(fx.srv.Listener.Addr().String())
	fx.port, _ = strconv.Atoi(p)
	return fx
}

// typedPassword is typed into the fixture's password field; it must not be
// stored anywhere.
const typedPassword = "Fixture-pass-91"

type keyHeader struct{ key string }

func (k keyHeader) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-BB-API-Key", k.key)
	return http.DefaultTransport.RoundTrip(r)
}

type agent struct {
	t  *testing.T
	cs *sdk.ClientSession
}

func connectHTTP(t *testing.T, f *stack, key string) agent {
	t.Helper()
	c := sdk.NewClient(&sdk.Implementation{Name: "integration", Version: "1"}, nil)
	cs, err := c.Connect(t.Context(), &sdk.StreamableClientTransport{Endpoint: f.base + "/mcp", HTTPClient: &http.Client{Transport: keyHeader{key}}, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return agent{t, cs}
}

func (a agent) result(name string, args map[string]any) *sdk.CallToolResult {
	a.t.Helper()
	ctx, cancel := context.WithTimeout(a.t.Context(), 4*time.Minute)
	defer cancel()
	res, err := a.cs.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		a.t.Fatalf("%s: %v", name, err)
	}
	return res
}

func text(res *sdk.CallToolResult) (string, []*sdk.ImageContent) {
	var sb strings.Builder
	var images []*sdk.ImageContent
	for _, c := range res.Content {
		switch v := c.(type) {
		case *sdk.TextContent:
			sb.WriteString(v.Text)
		case *sdk.ImageContent:
			images = append(images, v)
		}
	}
	return sb.String(), images
}

// call runs a tool that must succeed.
func (a agent) call(name string, args map[string]any) (string, []*sdk.ImageContent) {
	a.t.Helper()
	res := a.result(name, args)
	s, images := text(res)
	if res.IsError {
		a.t.Fatalf("%s failed: %s", name, s)
	}
	return s, images
}

// fail runs a tool that must report an error, and returns the message.
func (a agent) fail(name string, args map[string]any) string {
	a.t.Helper()
	res := a.result(name, args)
	s, _ := text(res)
	if !res.IsError {
		a.t.Fatalf("%s succeeded, want an error: %s", name, s)
	}
	return s
}

func refOf(t *testing.T, snapshot, role, name string) string {
	t.Helper()
	m := regexp.MustCompile(regexp.QuoteMeta(role+" \""+name+"\"") + `[^\n]*\[ref=(e\d+)\]`).FindStringSubmatch(snapshot)
	if m == nil {
		t.Fatalf("no %s %q in snapshot:\n%s", role, name, snapshot)
	}
	return m[1]
}

var linkPattern = regexp.MustCompile(`https?://[^\s"<>]+`)

func links(s string) []string { return linkPattern.FindAllString(s, -1) }

func linkWith(t *testing.T, s, part string) string {
	t.Helper()
	for _, l := range links(s) {
		if strings.Contains(l, part) {
			return l
		}
	}
	t.Fatalf("no link containing %q in:\n%s", part, s)
	return ""
}

func fetch(t *testing.T, url string) (int, string, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), b
}

var sessionPattern = regexp.MustCompile(`session ([0-9a-f-]{36})`)

func TestMCP(t *testing.T) {
	lc := net.ListenConfig{}
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	smtpAddr := ln.Addr().String()
	_ = ln.Close()
	t.Setenv("OPENBASE_INBOX_SMTP_ADDR", smtpAddr)
	f := newStack(t)
	fx := newFixture(t, smtpAddr)

	t.Run("authentication", func(t *testing.T) {
		for _, key := range []string{"", "wrong"} {
			r := f.json(t.Context(), "POST", "/mcp", key, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
			r.expect(t, 401, nil)
		}
	})

	a := connectHTTP(t, f, f.key)
	tools, err := a.cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, tool := range tools.Tools {
		have[tool.Name] = true
	}
	for _, name := range []string{"session_create", "sessions_list", "session_release", "navigate", "snapshot", "click", "type", "fill", "select_option", "press", "scroll", "hover", "drag", "decide_action",
		"screenshot", "extract", "tabs", "wait_for", "upload_file", "downloads", "console_logs", "network_requests", "live_view", "recording",
		"check_page", "visual_baseline_save", "visual_compare", "handoff", "wait_for_human", "record_flow", "perf_trace", "inbox_create", "inbox_messages",
		"tunnels_list", "tunnel_attach", "run_start", "run_end", "session_extend", "contexts_create", "contexts_list", "site_tools", "site_tool_call"} {
		if !have[name] {
			t.Errorf("tool %s is missing", name)
		}
	}
	// evaluate is off for a new project, so it is not offered (a call by name
	// still gets the reason, checked below).
	if have["evaluate"] {
		t.Error("evaluate is listed while it is off for the project")
	}
	if t.Failed() {
		t.FailNow()
	}

	// Session tools never start a session; page tools do (TestMCPSessionsStartThemselves).
	if msg := a.fail("session_extend", map[string]any{"seconds": 600}); !strings.Contains(msg, "no current session") {
		t.Fatalf("session_extend with no session: %s", msg)
	}
	if msg := a.fail("navigate", map[string]any{"url": "https://example.com", "sessionId": "not-a-uuid"}); !strings.Contains(msg, "not a session id") {
		t.Fatalf("bad session id message: %s", msg)
	}

	// The developer's tunnel.
	tctx, stopTunnel := context.WithCancel(t.Context())
	tunnelDone := make(chan error, 1)
	var tunnelOut bytes.Buffer
	tw := &syncWriter{w: &tunnelOut}
	go func() {
		tunnelDone <- tunnel.Run(tctx, tunnel.ClientOptions{BaseURL: f.base, APIKey: f.key, Port: fx.port, Out: tw})
	}()
	t.Cleanup(func() {
		stopTunnel()
		if err := <-tunnelDone; err != nil {
			t.Errorf("tunnel: %v", err)
		}
	})

	run, _ := a.call("run_start", map[string]any{"task": "sign up on the fixture app", "model": "integration-test"})
	runID := regexp.MustCompile(`run ([0-9a-f-]{36})`).FindStringSubmatch(run)[1]

	created, _ := a.call("session_create", map[string]any{"viewport": "desktop"})
	sid := sessionPattern.FindStringSubmatch(created)[1]
	if strings.Contains(created, "CDP connect URL") {
		t.Fatalf("session_create offered a CDP connect URL with evaluate off: %s", created)
	}
	// The stack's cleanup removes the session's container if a step fails
	// before the release at the end.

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
	home := fmt.Sprintf("http://localhost:%d/", fx.port)
	nav, _ := a.call("navigate", map[string]any{"url": home})
	if !strings.Contains(nav, "Fixture home") {
		time.Sleep(2 * time.Second)
		again, _ := text(a.result("navigate", map[string]any{"url": home}))
		reqs, _ := text(a.result("network_requests", nil))
		t.Fatalf("navigate through the tunnel: %s\nagain: %s\nrequests: %s\ntunnel client:\n%s\nsession logs:\n%s", nav, again, reqs, tw.String(), sessionLogs(f))
	}

	t.Run("snapshot and screenshot", func(t *testing.T) {
		snap, _ := a.call("snapshot", nil)
		refOf(t, snap, "link", "Sign up")
		if !strings.Contains(snap, "Fixture home") {
			t.Fatalf("snapshot: %s", snap)
		}
		_, images := a.call("screenshot", nil)
		if len(images) != 1 || images[0].MIMEType != "image/jpeg" || len(images[0].Data) < 1000 {
			t.Fatal("screenshot did not return a JPEG image")
		}
		if msg := a.fail("click", map[string]any{"ref": "e999999"}); msg == "" {
			t.Fatal("empty error for a stale ref")
		}
		if msg := a.fail("evaluate", map[string]any{"expression": "1+1"}); !strings.Contains(msg, "off for this project") {
			t.Fatalf("evaluate gate: %s", msg)
		}
		for _, u := range []string{"javascript:document.title='x'", " JavaScript:void(0)"} {
			if msg := a.fail("navigate", map[string]any{"url": u}); !strings.Contains(msg, "evaluate on") {
				t.Fatalf("navigate to %q with evaluate off: %s", u, msg)
			}
		}
		if msg := a.fail("tabs", map[string]any{"action": "open", "url": "javascript:1"}); !strings.Contains(msg, "evaluate on") {
			t.Fatalf("tab open with a javascript: URL: %s", msg)
		}
		if err := f.db.SetMCPEvaluate(t.Context(), f.project, true); err != nil {
			t.Fatal(err)
		}
		if v, _ := a.call("evaluate", map[string]any{"expression": "document.title"}); v != `"Fixture home"` {
			t.Fatalf("evaluate: %s", v)
		}
	})

	t.Run("check_page", func(t *testing.T) {
		report, images := a.call("check_page", map[string]any{"url": home})
		for _, v := range []string{"mobile 390x844", "tablet 820x1180", "desktop 1440x900"} {
			if !strings.Contains(report, v) {
				t.Fatalf("check_page lacks %s: %s", v, report)
			}
		}
		if len(images) != 3 {
			t.Fatalf("check_page returned %d screenshots, want 3", len(images))
		}
	})

	t.Run("visual baseline", func(t *testing.T) {
		a.fail("visual_compare", map[string]any{"name": "missing"})
		saved, _ := a.call("visual_baseline_save", map[string]any{"name": "main", "url": home, "label": "home", "viewports": []string{"desktop", "mobile"}})
		if !strings.Contains(saved, "2 shot(s)") {
			t.Fatalf("baseline save: %s", saved)
		}
		same, images := a.call("visual_compare", map[string]any{"name": "main", "url": home, "label": "home"})
		if !strings.Contains(same, "all 2 shot(s) match") || len(images) != 0 {
			t.Fatalf("unchanged page: %s", same)
		}
		fx.color.Store("#e8402a")
		changed, images := a.call("visual_compare", map[string]any{"name": "main", "url": home, "label": "home", "viewports": []string{"desktop"}})
		if !strings.Contains(changed, "home@desktop FAIL") || len(images) != 1 || images[0].MIMEType != "image/png" {
			t.Fatalf("changed page: %s", changed)
		}
		code, ctype, body := fetch(t, linkWith(t, changed, "/v1/x/artifacts/"))
		if code != 200 || ctype != "image/png" || !bytes.HasPrefix(body, []byte("\x89PNG")) {
			t.Fatalf("diff artifact: %d %s", code, ctype)
		}
		loose, _ := a.call("visual_compare", map[string]any{"name": "main", "url": home, "label": "home", "viewports": []string{"desktop"}, "maxDiffRatio": 0.9})
		if !strings.Contains(loose, "all 1 shot(s) match") {
			t.Fatalf("maxDiffRatio: %s", loose)
		}
		fx.color.Store("#2a6df4")
	})

	t.Run("signup with a test inbox", func(t *testing.T) {
		created, _ := a.call("inbox_create", nil)
		address := regexp.MustCompile(`address: (\S+@\S+)`).FindStringSubmatch(created)[1]
		a.call("navigate", map[string]any{"url": home + "signup"})
		snap, _ := a.call("snapshot", map[string]any{"interactive": true})
		a.call("fill", map[string]any{"ref": refOf(t, snap, "textbox", "Email"), "value": address})
		// The password goes in by ref, so only the browser can tell it is secret.
		a.call("fill", map[string]any{"ref": refOf(t, snap, "textbox", "Password"), "value": typedPassword})
		if page, _ := a.call("extract", nil); strings.Contains(page, typedPassword) || !strings.Contains(page, "[hidden]") {
			t.Fatalf("extract shows the password field's value: %s", page)
		}
		after, _ := a.call("click", map[string]any{"ref": refOf(t, snap, "button", "Create account")})
		if !strings.Contains(after, "Check your email") {
			t.Fatalf("after submit: %s", after)
		}
		mail, _ := a.call("inbox_messages", map[string]any{"inbox": address, "waitSeconds": 30})
		if !strings.Contains(mail, "subject: Verify your email") {
			t.Fatalf("inbox: %s", mail)
		}
		verify := linkWith(t, mail, "/verify?token=")
		a.call("navigate", map[string]any{"url": verify})
		a.call("wait_for", map[string]any{"text": "Email verified", "timeoutMs": 10000})
		if msg := a.fail("wait_for", map[string]any{"text": "never shown", "timeoutMs": 500}); msg == "" {
			t.Fatal("empty wait_for timeout error")
		}
	})

	t.Run("record_flow", func(t *testing.T) {
		out, _ := a.call("record_flow", map[string]any{"steps": []map[string]any{
			{"action": "navigate", "url": home, "caption": "Open the home page"},
			{"action": "click", "selector": "a[href='/signup']", "caption": "Go to sign up"},
			{"action": "fill", "selector": "#email", "value": "demo@example.com", "caption": "Enter an email", "holdMs": 400},
		}})
		code, ctype, mp4 := fetch(t, linkWith(t, out, "download=1"))
		if code != 200 || ctype != "video/mp4" || len(mp4) < 1000 || !bytes.Contains(mp4[:64], []byte("ftyp")) {
			t.Fatalf("mp4: %d %s %d bytes", code, ctype, len(mp4))
		}
		var gif string
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, "flow.gif") {
				gif = linkWith(t, line, "/v1/x/artifacts/")
			}
		}
		if gif == "" {
			t.Fatalf("no GIF: %s", out)
		}
		if code, _, body := fetch(t, gif); code != 200 || !bytes.HasPrefix(body, []byte("GIF89a")) {
			t.Fatalf("gif: %d", code)
		}
		if n := strings.Count(out, "step "); n != 3 {
			t.Fatalf("want 3 step screenshots, got %d: %s", n, out)
		}
		if msg := a.fail("record_flow", map[string]any{"steps": []map[string]any{{"action": "teleport"}}}); !strings.Contains(msg, "unknown action") {
			t.Fatalf("bad step: %s", msg)
		}
	})

	t.Run("perf_trace", func(t *testing.T) {
		out, _ := a.call("perf_trace", map[string]any{"url": home, "settleMs": 500})
		if !strings.Contains(out, "TTFB") || !strings.Contains(out, "CLS") {
			t.Fatalf("perf: %s", out)
		}
		code, _, body := fetch(t, linkWith(t, out, "/v1/x/artifacts/"))
		var har struct {
			Log struct{ Entries []map[string]any }
		}
		if code != 200 || json.Unmarshal(body, &har) != nil || len(har.Log.Entries) == 0 {
			t.Fatalf("HAR: %d %.200s", code, body)
		}
	})

	t.Run("human handoff", func(t *testing.T) {
		out, _ := a.call("handoff", map[string]any{"message": "Please confirm the page looks right", "ttlSeconds": 120})
		share := linkWith(t, out, "/handoff/")
		hid := regexp.MustCompile(`handoff ([0-9a-f-]{36})`).FindStringSubmatch(out)[1]
		if code, ctype, _ := fetch(t, share); code != 200 || !strings.HasPrefix(ctype, "text/html") {
			t.Fatalf("handoff page: %d %s", code, ctype)
		}
		token := share[strings.Index(share, "token=")+6:]
		if !strings.HasPrefix(token, "agent_") {
			t.Fatal("the link does not say that the agent has it")
		}
		f.json(t.Context(), "GET", "/handoff/"+hid+"/state?token=wrong", "", "").expect(t, 404, nil)
		var state struct {
			Message, LiveURL string
			AllowInput, Done bool
		}
		f.json(t.Context(), "GET", "/handoff/"+hid+"/state?token="+token, "", "").expect(t, 200, &state)
		if state.Message != "Please confirm the page looks right" || !state.AllowInput || state.Done || !strings.Contains(state.LiveURL, "handoff="+hid) {
			t.Fatalf("handoff state: %+v", state)
		}
		if code, _, _ := fetch(t, f.base+state.LiveURL); code != 200 {
			t.Fatalf("live view through handoff: %d", code)
		}
		if code, _, body := fetch(t, f.base+strings.Replace(state.LiveURL, "?", "/pages?", 1)); code != 200 {
			t.Fatalf("live pages through handoff: %d %.200s", code, body)
		}
		if msg := a.fail("wait_for_human", map[string]any{"handoffId": hid, "timeoutSeconds": 1}); !strings.Contains(msg, "no one pressed Done") {
			t.Fatalf("wait timeout: %s", msg)
		}
		// A live view opened through the link is closed when someone presses Done.
		viewer := openLive(t, f, state.LiveURL)
		go func() {
			time.Sleep(1500 * time.Millisecond)
			f.json(context.Background(), "POST", "/handoff/"+hid+"/done?token="+token, "", `{"note":"looks good"}`)
		}()
		done, _ := a.call("wait_for_human", map[string]any{"handoffId": hid, "timeoutSeconds": 30})
		if !strings.Contains(done, "note: looks good") {
			t.Fatalf("wait_for_human: %s", done)
		}
		if code := closeCode(t, viewer, 10*time.Second); code != 4001 {
			t.Fatalf("open live view after Done: close code %d, want 4001", code)
		}
		// Done is idempotent and keeps the first note; the live view ends.
		var again struct{ Done bool }
		f.json(t.Context(), "POST", "/handoff/"+hid+"/done?token="+token, "", `{"note":"changed"}`).expect(t, 200, &again)
		if !again.Done {
			t.Fatal("second Done did not report done")
		}
		pages := f.base + strings.Replace(state.LiveURL, "?", "/pages?", 1)
		if code, _, body := fetch(t, pages); code != 401 {
			t.Fatalf("live pages after Done: %d %.200s, want 401", code, body)
		}
		if h, _ := a.call("wait_for_human", map[string]any{"handoffId": hid, "timeoutSeconds": 1}); !strings.Contains(h, "note: looks good") {
			t.Fatalf("note after a second Done: %s", h)
		}
	})

	t.Run("live view socket accepts only the public and allowed origins", func(t *testing.T) {
		token := "origin-check-handoff-token-0123456789"
		h, err := f.db.CreateHandoff(t.Context(), store.Handoff{ProjectID: f.project, SessionID: sid, Message: "origin",
			ExpiresAt: time.Now().Add(time.Minute)}, auth.Digest(token))
		if err != nil {
			t.Fatal(err)
		}
		live := "/live/" + sid + "?handoff=" + h.ID + "&token=" + token
		var pages []struct{ ID string }
		f.json(t.Context(), "GET", strings.Replace(live, "?", "/pages?", 1), "", "").expect(t, 200, &pages)
		if len(pages) == 0 {
			t.Fatal("live view lists no pages")
		}
		socket := "ws" + strings.TrimPrefix(f.base, "http") + strings.Replace(live, "?", "/ws?", 1) + "&pageId=" + pages[0].ID
		open := func(origin string) int {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			c, resp, err := websocket.Dial(ctx, socket, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {origin}}}) //nolint:bodyclose // Dial owns the upgrade response body.
			if err == nil {
				_ = c.Close(websocket.StatusNormalClosure, "")
				return http.StatusSwitchingProtocols
			}
			if resp == nil {
				t.Fatalf("dial from %s: %v", origin, err)
			}
			return resp.StatusCode
		}
		for origin, want := range map[string]int{
			f.base:                     http.StatusSwitchingProtocols,
			liveEmbedOrigin:            http.StatusSwitchingProtocols,
			"https://evil.example.com": http.StatusForbidden,
			"null":                     http.StatusForbidden,
			strings.Replace(f.base, "http://", "https://", 1): http.StatusForbidden,
		} {
			if got := open(origin); got != want {
				t.Errorf("live socket from Origin %q: HTTP %d, want %d", origin, got, want)
			}
		}
	})

	t.Run("a person's live view lays the page out at its window, in binary frames", func(t *testing.T) {
		// What a viewer opened through the link does: fit=1 lays the page
		// out at the window's size; frames=bin gets frames as binary
		// messages the server acknowledges.
		link := func(input bool) string {
			token := "fit-handoff-token-" + uuid.NewString()
			h, err := f.db.CreateHandoff(t.Context(), store.Handoff{ProjectID: f.project, SessionID: sid, Message: "fit", AllowInput: input,
				ExpiresAt: time.Now().Add(2 * time.Minute)}, auth.Digest(token))
			if err != nil {
				t.Fatal(err)
			}
			return "/live/" + sid + "?handoff=" + h.ID + "&token=" + token + "&frames=bin"
		}
		// call sends a command and returns its reply's error message ("" for none),
		// skipping frames and events.
		var seq int64
		call := func(c *websocket.Conn, method string, params any) string {
			seq++
			id := seq
			if err := wsjson.Write(t.Context(), c, map[string]any{"id": id, "method": method, "params": params}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			for {
				typ, data, err := c.Read(ctx)
				if err != nil {
					t.Fatalf("%s: no reply: %v", method, err)
				}
				var m struct {
					ID    int64
					Error *struct{ Message string }
				}
				if typ == websocket.MessageText && json.Unmarshal(data, &m) == nil && m.ID == id {
					if m.Error != nil {
						return m.Error.Message
					}
					return ""
				}
			}
		}
		// frame reads the next binary frame: its metadata and JPEG size. The
		// viewer never acknowledges: the server does.
		frame := func(c *websocket.Conn) (deviceWidth, deviceHeight float64, w, h int) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			for {
				typ, data, err := c.Read(ctx)
				if err != nil {
					t.Fatalf("no binary frame: %v", err)
				}
				if typ == websocket.MessageText && bytes.Contains(data, []byte("Page.screencastFrame")) {
					t.Fatal("a frames=bin viewer got a JSON frame")
				}
				if typ != websocket.MessageBinary {
					continue
				}
				n := binary.BigEndian.Uint32(data)
				var head struct {
					Metadata struct{ DeviceWidth, DeviceHeight float64 }
				}
				if err := json.Unmarshal(data[4:4+n], &head); err != nil {
					t.Fatal(err)
				}
				cfg, err := jpeg.DecodeConfig(bytes.NewReader(data[4+n:]))
				if err != nil {
					t.Fatalf("frame is not a JPEG: %v", err)
				}
				return head.Metadata.DeviceWidth, head.Metadata.DeviceHeight, cfg.Width, cfg.Height
			}
		}
		cast := map[string]any{"format": "jpeg", "quality": 80, "maxWidth": 1800, "maxHeight": 1280, "everyNthFrame": 1}

		watch := openLive(t, f, link(false))
		if msg := call(watch, "Page.startScreencast", cast); msg != "" {
			t.Fatalf("watch-only screencast: %s", msg)
		}
		agentW, agentH, _, _ := frame(watch)
		if msg := call(watch, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 900, "height": 640, "deviceScaleFactor": 2}); msg == "" {
			t.Fatal("a watch-only link laid out the agent's page")
		}
		_ = watch.Close(websocket.StatusNormalClosure, "")

		person := openLive(t, f, link(true))
		for _, bad := range []map[string]any{{"width": 100, "height": 640, "deviceScaleFactor": 1}, {"width": 900, "height": 640, "deviceScaleFactor": 4}} {
			if msg := call(person, "Emulation.setDeviceMetricsOverride", bad); msg == "" {
				t.Fatalf("fit %v accepted", bad)
			}
		}
		if msg := call(person, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 900, "height": 640, "deviceScaleFactor": 0, "screenWidth": 1}); msg != "" {
			t.Fatalf("fit: %s", msg)
		}
		if msg := call(person, "Page.startScreencast", cast); msg != "" {
			t.Fatalf("screencast: %s", msg)
		}
		// Frames keep coming with no ack from the viewer: the server sends
		// them. (Chromium stops after a frame or two that nobody acks.) The
		// page animates while the loops read.
		if msg := call(person, "Page.navigate", map[string]any{"url": "data:text/html," + url.PathEscape(`<body style="margin:0"><div id="d" style="width:100vw;height:100vh"></div><script>let n=0;(function f(){d.style.background="hsl("+(n++%360)+",70%,50%)";requestAnimationFrame(f)})()</script>`)}); msg != "" {
			t.Fatalf("navigate: %s", msg)
		}
		// Chromium reports the fitted size in a frame's metadata one frame
		// before its surface is resized, so the first frames after a fit can
		// still hold the old surface scaled to the new width. The next ones
		// are shown 1:1.
		fitted := ""
		for range 20 {
			dw, dh, w, h := frame(person)
			if dw == 900 && dh == 640 && w == 900 && h == 640 {
				fitted = ""
				break
			}
			fitted = fmt.Sprintf("page %vx%v, JPEG %dx%d", dw, dh, w, h)
		}
		if fitted != "" {
			t.Fatalf("fitted frames: last was %s; want 900x640 shown 1:1", fitted)
		}
		for i := range 12 {
			if dw, _, _, _ := frame(person); dw != 900 {
				t.Fatalf("frame %d: page width %v", i, dw)
			}
		}
		_ = person.Close(websocket.StatusNormalClosure, "")

		// The page goes back to the agent's layout when the person's view closes.
		deadline := time.Now().Add(15 * time.Second)
		for {
			again := openLive(t, f, link(false))
			if msg := call(again, "Page.startScreencast", cast); msg != "" {
				t.Fatalf("screencast after: %s", msg)
			}
			dw, dh, _, _ := frame(again)
			_ = again.Close(websocket.StatusNormalClosure, "")
			if dw == agentW && dh == agentH {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("after the person left the page is %vx%v, want the agent's %vx%v", dw, dh, agentW, agentH)
			}
			time.Sleep(500 * time.Millisecond)
		}
	})

	t.Run("handoff expiry closes an open live view", func(t *testing.T) {
		token := "expiring-handoff-token-0123456789"
		h, err := f.db.CreateHandoff(t.Context(), store.Handoff{ProjectID: f.project, SessionID: sid, Message: "short",
			ExpiresAt: time.Now().Add(4 * time.Second)}, auth.Digest(token))
		if err != nil {
			t.Fatal(err)
		}
		viewer := openLive(t, f, "/live/"+sid+"?handoff="+h.ID+"&token="+token)
		start := time.Now()
		if code := closeCode(t, viewer, 15*time.Second); code != 4001 {
			t.Fatalf("open live view after expiry: close code %d, want 4001", code)
		}
		if time.Now().Before(h.ExpiresAt.Add(-time.Second)) {
			t.Fatalf("closed %s after opening, before the handoff expired", time.Since(start))
		}
	})

	// Clients sharing a key see and drive their own sessions by default.
	t.Run("session owners", func(t *testing.T) {
		b := connectHTTP(t, f, f.key) // same key and client name, another connection
		if list, _ := b.call("sessions_list", nil); strings.Contains(list, sid) || !strings.Contains(list, "all=true") {
			t.Fatalf("another client's default list:\n%s", list)
		}
		if list, _ := b.call("sessions_list", map[string]any{"all": true}); !strings.Contains(list, sid+" RUNNING") || !strings.Contains(list, "started by integration #") {
			t.Fatalf("all=true list:\n%s", list)
		}
		if list, _ := a.call("sessions_list", nil); !strings.Contains(list, sid) || strings.Contains(list, "started by") {
			t.Fatalf("the owner's own list:\n%s", list)
		}
		for name, args := range map[string]map[string]any{
			"session_use":   {"sessionId": sid},
			"navigate":      {"sessionId": sid, "url": home},
			"tunnel_attach": {"sessionId": sid},
		} {
			msg := b.fail(name, args)
			if !strings.Contains(msg, "started by integration #") || !strings.Contains(msg, "force=true") {
				t.Fatalf("%s on another client's session: %s", name, msg)
			}
		}
		if out, _ := b.call("session_use", map[string]any{"sessionId": sid, "force": true}); !strings.Contains(out, "now current (started by integration #") {
			t.Fatalf("forced session_use: %s", out)
		}
		if out, _ := b.call("navigate", map[string]any{"url": home}); !strings.Contains(out, "Fixture home") {
			t.Fatalf("navigate after force: %s", out)
		}
		// A session the same key started over REST is the key holder's.
		rest := f.create(t, f.key, "{}")
		b.call("session_use", map[string]any{"sessionId": rest.ID})
		b.call("session_release", map[string]any{"sessionId": rest.ID})
	})

	t.Run("project isolation", func(t *testing.T) {
		other := connectHTTP(t, f, f.otherKey)
		if msg := other.fail("session_use", map[string]any{"sessionId": sid}); !strings.Contains(msg, "not found") {
			t.Fatalf("other project reached the session: %s", msg)
		}
		if list, _ := other.call("tunnels_list", nil); !strings.Contains(list, "no tunnels") {
			t.Fatalf("other project sees tunnels: %s", list)
		}
	})

	t.Run("stdio bridge", func(t *testing.T) {
		bin := filepath.Join(t.TempDir(), "openbase")
		if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "./cmd/openbase").CombinedOutput(); err != nil {
			t.Fatalf("build: %v: %s", err, out)
		}
		// The full profile lists every tool; the default (core) lists 13
		// and forwards the rest by name.
		cmd := exec.CommandContext(t.Context(), bin, "mcp", "--profile", "full")
		cmd.Env = append(os.Environ(), "OPENBASE_URL="+f.base, "OPENBASE_API_KEY="+f.key)
		c := sdk.NewClient(&sdk.Implementation{Name: "integration-stdio", Version: "1"}, nil)
		cs, err := c.Connect(t.Context(), &sdk.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cs.Close() }()
		s := agent{t, cs}
		// Compare with the HTTP list now, not the one from the start: the
		// project turned evaluate on in between, which adds it to both.
		want, err := a.cs.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		list, err := cs.ListTools(t.Context(), nil)
		// The bridge serves every server tool, plus its own tunnel_open.
		if err != nil || len(list.Tools) != len(want.Tools)+1 {
			t.Fatalf("stdio tools: %v (%d, want the server's %d plus tunnel_open)", err, len(list.Tools), len(want.Tools))
		}
		if msg := s.fail("session_use", map[string]any{"sessionId": sid}); !strings.Contains(msg, "started by integration #") {
			t.Fatalf("stdio session_use on another client's session: %s", msg)
		}
		s.call("session_use", map[string]any{"sessionId": sid, "force": true})
		out, _ := s.call("navigate", map[string]any{"url": home})
		if !strings.Contains(out, "Fixture home") {
			t.Fatalf("stdio navigate: %s", out)
		}
		_, images := s.call("screenshot", map[string]any{"format": "png"})
		if len(images) != 1 || images[0].MIMEType != "image/png" {
			t.Fatal("stdio screenshot")
		}
		s.fail("tunnel_attach", map[string]any{"tunnelId": "nope"})
		// The bridge labels its sessions with the local client's name.
		created, _ := s.call("session_create", nil)
		own := strings.Fields(created)[1]
		if list, _ := a.call("sessions_list", map[string]any{"all": true}); !strings.Contains(list, own) || !regexp.MustCompile(regexp.QuoteMeta(own)+` .*started by integration-stdio #[A-Z2-7]{8} \(API key [0-9a-f]{8}\)`).MatchString(list) {
			t.Fatalf("the bridge's session is not labelled with its client:\n%s", list)
		}
		s.call("session_release", nil)
	})

	t.Run("run steps", func(t *testing.T) {
		ended, _ := a.call("run_end", map[string]any{"status": "passed", "outcome": "signed up and verified", "score": 1})
		if !strings.Contains(ended, "run "+runID+" passed") {
			t.Fatalf("run_end: %s", ended)
		}
		grader := linkWith(t, ended, "/verdicts?token=")
		r := f.json(t.Context(), "POST", strings.TrimPrefix(grader, f.base), "", `{"grader":"integration","passed":true,"score":1}`)
		if r.status != 201 && r.status != 200 {
			t.Fatalf("verdict: %d %s", r.status, r.data)
		}
		var steps struct {
			Steps []struct {
				Name, SessionID, ScreenshotID, Error string
			}
		}
		raw := f.json(t.Context(), "GET", "/v1/x/runs/"+runID+"/steps?limit=500", f.key, "")
		raw.expect(t, 200, &steps)
		// Typed secrets and credentials in links never reach the run record.
		if bytes.Contains(raw.data, []byte(typedPassword)) {
			t.Error("run steps contain the typed password")
		}
		if m := regexp.MustCompile(`(?i)(signingKey|token)=[^\[]`).FindSubmatch(raw.data); m != nil {
			t.Errorf("run steps contain an unredacted %s value", m[1])
		}
		if !bytes.Contains(raw.data, []byte("[redacted]")) || !bytes.Contains(raw.data, []byte(fmt.Sprintf("[%d chars]", len(typedPassword)))) {
			t.Errorf("run steps show no placeholders for redacted values")
		}
		seen, shots := map[string]bool{}, 0
		for _, st := range steps.Steps {
			seen[st.Name] = true
			if st.ScreenshotID != "" {
				shots++
			}
		}
		for _, name := range []string{"session_create", "navigate", "snapshot", "check_page", "visual_compare", "record_flow", "wait_for_human"} {
			if !seen[name] {
				t.Errorf("no %s step", name)
			}
		}
		if shots == 0 {
			t.Error("no step has a screenshot")
		}
		var info struct{ SessionID, Status string }
		f.json(t.Context(), "GET", "/v1/x/runs/"+runID, f.key, "").expect(t, 200, &info)
		if info.SessionID != sid || info.Status != "passed" {
			t.Fatalf("run: %+v", info)
		}
		a.fail("run_end", nil)
	})

	t.Run("session_extend", func(t *testing.T) {
		if !strings.Contains(created, "each tool call keeps it 1800 s more") {
			t.Fatalf("session_create should end the session on inactivity: %s", created)
		}
		out, _ := a.call("session_extend", map[string]any{"seconds": 3600})
		if !strings.Contains(out, "session "+sid+" now ends at") || !strings.Contains(out, "3600 s past the call") {
			t.Fatalf("session_extend: %s", out)
		}
		info, _ := a.call("session_info", nil)
		end := regexp.MustCompile(`expires (\S+)`).FindStringSubmatch(info)
		if at, err := time.Parse(time.RFC3339, end[1]); err != nil || time.Until(at) < 3500*time.Second {
			t.Fatalf("session_info after extend: %s", info)
		}
	})

	t.Run("contexts", func(t *testing.T) {
		if out, _ := a.call("contexts_create", map[string]any{"name": "fixture-login"}); !strings.Contains(out, "context fixture-login created") {
			t.Fatalf("contexts_create: %s", out)
		}
		if msg := a.fail("contexts_create", map[string]any{"name": "fixture-login"}); !strings.Contains(msg, "already exists") {
			t.Fatalf("duplicate name: %s", msg)
		}
		if out, _ := a.call("contexts_list", nil); !strings.Contains(out, "fixture-login") {
			t.Fatalf("contexts_list: %s", out)
		}
		if msg := a.fail("session_create", map[string]any{"contextId": "no-such-context"}); !strings.Contains(msg, "no context named") {
			t.Fatalf("unknown context name: %s", msg)
		}
	})

	t.Run("release", func(t *testing.T) {
		if out, _ := a.call("session_release", map[string]any{"sessionId": sid}); !strings.Contains(out, "session "+sid+" released") {
			t.Fatalf("session_release: %s", out)
		}
		// Calls on the ended session say which one, when and why.
		for _, args := range []map[string]any{{"sessionId": sid}, nil} {
			msg := a.fail("snapshot", args)
			if !strings.Contains(msg, "session "+sid+" ended at") || !strings.Contains(msg, "(released)") || !strings.Contains(msg, "session_create") || strings.Contains(msg, "no current session") {
				t.Fatalf("call after release (%v): %s", args, msg)
			}
		}
	})
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprint(s.w)
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// sessionLogs returns the tail of every session container's log, for failure
// messages.
func sessionLogs(f *stack) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ids, err := exec.CommandContext(ctx, "docker", "ps", "-aq", "--filter", "label=openbase.network="+f.network).Output()
	if err != nil {
		return err.Error()
	}
	var b strings.Builder
	for _, id := range strings.Fields(string(ids)) {
		out, _ := exec.CommandContext(ctx, "docker", "logs", "--tail", "80", id).CombinedOutput()
		b.WriteString("== " + id + "\n" + string(out))
	}
	return b.String()
}

// openLive opens a live-view socket on the session's first page.
func openLive(t *testing.T, f *stack, liveURL string) *websocket.Conn {
	t.Helper()
	var pages []struct{ ID string }
	f.json(t.Context(), "GET", strings.Replace(liveURL, "?", "/pages?", 1), "", "").expect(t, 200, &pages)
	if len(pages) == 0 {
		t.Fatal("live view lists no pages")
	}
	return dial(t, "ws"+strings.TrimPrefix(f.base, "http")+strings.Replace(liveURL, "?", "/ws?", 1)+"&pageId="+pages[0].ID)
}

// closeCode reads until the server closes the socket and returns its close
// code, or -1 when it stays open past within.
func closeCode(t *testing.T, c *websocket.Conn, within time.Duration) websocket.StatusCode {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	for {
		if _, _, err := c.Read(ctx); err != nil {
			return websocket.CloseStatus(err)
		}
	}
}
