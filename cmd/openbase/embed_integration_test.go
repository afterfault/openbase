// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type embedLinks struct {
	SessionID, Scope, Token, ViewerURL, EventsURL, EventsWSURL string
	ExpiresAt                                                  time.Time
}

// streamEvent is one activity event as a client receives it.
type streamEvent struct {
	V         int
	Seq       int64
	Type      string
	SessionID string
	Data      map[string]any
	raw       []byte
}

// eventStream reads an SSE activity stream.
type eventStream struct {
	mu     sync.Mutex
	events []streamEvent
	ended  string // the closing SSE event (end, revoked), or "eof"
	more   chan struct{}
	cancel context.CancelFunc
}

func openEvents(t *testing.T, link string, header map[string]string) *eventStream {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, "GET", link, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:bodyclose // the reader goroutine closes it.
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		_ = resp.Body.Close()
		t.Fatalf("events: HTTP %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	s := &eventStream{more: make(chan struct{}, 1), cancel: cancel}
	t.Cleanup(cancel)
	go func() {
		defer func() { _ = resp.Body.Close() }()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		var id, kind, data string
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				s.mu.Lock()
				switch {
				case kind != "":
					s.ended = kind
				case data != "":
					var e streamEvent
					if json.Unmarshal([]byte(data), &e) == nil {
						e.raw = []byte(data)
						if strconv.FormatInt(e.Seq, 10) != id {
							e.Type = "id mismatch: " + id
						}
						s.events = append(s.events, e)
					}
				}
				s.mu.Unlock()
				select {
				case s.more <- struct{}{}:
				default:
				}
				id, kind, data = "", "", ""
			case strings.HasPrefix(line, "id: "):
				id = line[4:]
			case strings.HasPrefix(line, "event: "):
				kind = line[7:]
			case strings.HasPrefix(line, "data: "):
				data = line[6:]
			}
		}
		s.mu.Lock()
		if s.ended == "" {
			s.ended = "eof"
		}
		s.mu.Unlock()
		select {
		case s.more <- struct{}{}:
		default:
		}
	}()
	return s
}

// until waits for an event matching ok and returns every event so far.
func (s *eventStream) until(t *testing.T, within time.Duration, what string, ok func(streamEvent) bool) []streamEvent {
	t.Helper()
	deadline := time.After(within)
	for {
		s.mu.Lock()
		list := slices.Clone(s.events)
		ended := s.ended
		s.mu.Unlock()
		if slices.ContainsFunc(list, ok) {
			return list
		}
		if ended != "" {
			t.Fatalf("stream ended (%s) before %s; got %s", ended, what, types(list))
		}
		select {
		case <-s.more:
		case <-time.After(200 * time.Millisecond):
		case <-deadline:
			t.Fatalf("no %s within %s; got %s", what, within, types(list))
		}
	}
}

// closed waits until the stream ends and returns how.
func (s *eventStream) closed(within time.Duration) string {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		ended := s.ended
		s.mu.Unlock()
		if ended != "" {
			return ended
		}
		select {
		case <-s.more:
		case <-time.After(50 * time.Millisecond):
		}
	}
	return ""
}

func types(list []streamEvent) string {
	var out []string
	for _, e := range list {
		s := e.Type
		if a, _ := e.Data["action"].(string); a != "" {
			s += "(" + a + ")"
		}
		if tool, _ := e.Data["tool"].(string); tool != "" {
			s += "(" + tool + ")"
		}
		out = append(out, strconv.FormatInt(e.Seq, 10)+":"+s)
	}
	return strings.Join(out, " ")
}

func isEvent(typ string, fields map[string]any) func(streamEvent) bool {
	return func(e streamEvent) bool {
		if e.Type != typ {
			return false
		}
		for k, v := range fields {
			if e.Data[k] != v {
				return false
			}
		}
		return true
	}
}

func indexOf(t *testing.T, list []streamEvent, from int, what string, ok func(streamEvent) bool) int {
	t.Helper()
	for i := from; i < len(list); i++ {
		if ok(list[i]) {
			return i
		}
	}
	t.Fatalf("no %s after event %d: %s", what, from, types(list))
	return -1
}

// validateEvents checks every event against spec/events.
func validateEvents(t *testing.T, list []streamEvent) {
	t.Helper()
	schemas := map[string]*jsonschema.Resolved{}
	for _, e := range list {
		rs := schemas[e.Type]
		if rs == nil {
			raw, err := os.ReadFile(filepath.Join("spec", "events", e.Type+".schema.json"))
			if err != nil {
				t.Fatalf("event type %q has no schema: %v", e.Type, err)
			}
			var s jsonschema.Schema
			if err := json.Unmarshal(raw, &s); err != nil {
				t.Fatal(err)
			}
			if rs, err = s.Resolve(nil); err != nil {
				t.Fatal(err)
			}
			schemas[e.Type] = rs
		}
		var v any
		if err := json.Unmarshal(e.raw, &v); err != nil {
			t.Fatal(err)
		}
		if err := rs.Validate(v); err != nil {
			t.Errorf("event %s does not match its schema: %v", e.raw, err)
		}
	}
}

func TestEmbed(t *testing.T) {
	network := "openbase-embed-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=embed", network)
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	site, _ := siteServer(t, gw)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gw+"/32")
	t.Setenv("OPENBASE_EVENT_STREAMS_PER_TOKEN", "4")
	f := newStackOn(t, network)
	siteHost := strings.TrimPrefix(site, "http://")
	siteHost = siteHost[:strings.LastIndex(siteHost, ":")]

	t.Run("activity stream, control and revoke", func(t *testing.T) {
		b := f.create(t, f.key, `{}`)
		path := "/v1/x/sessions/" + b.ID + "/embed-tokens"
		f.json(t.Context(), "POST", path, f.key, `{"scope":"admin"}`).expect(t, 400, nil)
		f.json(t.Context(), "POST", path, f.key, `{"ttlSeconds":5}`).expect(t, 400, nil)
		f.json(t.Context(), "POST", path, f.otherKey, `{}`).expect(t, 404, nil)
		f.json(t.Context(), "POST", path, "", `{}`).expect(t, 401, nil)
		var view, ctl embedLinks
		r := f.json(t.Context(), "POST", path, f.key, `{"scope":"view"}`)
		r.expect(t, 201, &view)
		for _, secret := range []string{f.key, b.SigningKey, b.ConnectURL, f.secret} {
			if strings.Contains(string(r.data), secret) {
				t.Fatalf("embed token response carries a secret: %s", r.data)
			}
		}
		f.json(t.Context(), "POST", path, f.key, `{"scope":"control","ttlSeconds":600}`).expect(t, 201, &ctl)
		if view.Scope != "view" || ctl.Scope != "control" || !strings.HasPrefix(view.EventsURL, f.base+"/v1/x/sessions/"+b.ID+"/events?token=") ||
			!strings.HasPrefix(view.ViewerURL, f.base+"/live/"+b.ID+"?live=") || time.Until(ctl.ExpiresAt) < 9*time.Minute {
			t.Fatalf("links %+v %+v", view, ctl)
		}
		f.json(t.Context(), "GET", "/v1/x/sessions/"+b.ID+"/events", "", "").expect(t, 401, nil)
		f.json(t.Context(), "GET", "/v1/x/sessions/"+b.ID+"/events?token=nope", "", "").expect(t, 401, nil)
		f.call(t.Context(), "GET", "/v1/x/sessions/"+b.ID+"/events?token="+url.QueryEscape(view.Token), "", nil, map[string]string{"Origin": "https://elsewhere.example"}).expect(t, 403, nil)
		f.call(t.Context(), "OPTIONS", "/v1/x/sessions/"+b.ID+"/events", "", nil, map[string]string{"Origin": liveEmbedOrigin}).expect(t, 204, nil)

		events := openEvents(t, view.EventsURL, map[string]string{"Origin": liveEmbedOrigin})
		a := connectHTTP(t, f, f.key)
		res := a.result("session_use", map[string]any{"sessionId": b.ID})
		ob, _ := res.Meta["openbase"].(map[string]any)
		if ob["sessionId"] != b.ID || !strings.HasPrefix(ob["viewerUrl"].(string), f.base+"/live/"+b.ID) || ob["eventsUrl"] == "" || ob["embedToken"] == "" {
			t.Fatalf("session_use _meta %v", res.Meta)
		}
		a.call("navigate", map[string]any{"url": site + "/"})
		res = a.result("click", map[string]any{"selector": "p"})
		if res.IsError {
			s, _ := text(res)
			t.Fatal(s)
		}
		if ob, _ := res.Meta["openbase"].(map[string]any); ob["sessionId"] != b.ID {
			t.Fatalf("click _meta %v", res.Meta)
		}
		list := events.until(t, 30*time.Second, "click finished", isEvent("step.finished", map[string]any{"tool": "click"}))
		for i, e := range list {
			if e.Seq != list[0].Seq+int64(i) || e.V != 1 || e.SessionID != b.ID {
				t.Fatalf("event %d out of order: %s", i, types(list))
			}
		}
		i := indexOf(t, list, 0, "navigate started", isEvent("step.started", map[string]any{"tool": "navigate"}))
		i = indexOf(t, list, i, "navigation", func(e streamEvent) bool {
			// pageId is the tab's id in the live view, which the embed uses.
			pageID, _ := e.Data["pageId"].(string)
			return e.Type == "navigation" && strings.HasPrefix(e.Data["url"].(string), site) && pageID != "" && pageID != e.Data["tab"]
		})
		i = indexOf(t, list, i, "navigate finished", isEvent("step.finished", map[string]any{"tool": "navigate", "ok": true}))
		if page, _ := list[i].Data["page"].(map[string]any); page["verdict"] != "ok" || page["status"] != float64(200) {
			t.Fatalf("navigate verdict %s", list[i].raw)
		}
		i = indexOf(t, list, i, "click started", isEvent("step.started", map[string]any{"tool": "click"}))
		clickStart := list[i].Seq
		for _, action := range []string{"move", "down", "up", "click"} {
			i = indexOf(t, list, i, "pointer "+action, isEvent("pointer", map[string]any{"action": action}))
		}
		indexOf(t, list, i, "click finished", isEvent("step.finished", map[string]any{"tool": "click", "ok": true}))

		// Resume: Last-Event-ID and ?after= both start after the given seq.
		again := openEvents(t, view.EventsURL, map[string]string{"Last-Event-ID": strconv.FormatInt(clickStart-1, 10)})
		if got := again.until(t, 10*time.Second, "resumed event", func(streamEvent) bool { return true }); got[0].Seq != clickStart || got[0].Type != "step.started" {
			t.Fatalf("Last-Event-ID resumed at %s", types(got))
		}
		again.cancel()
		again = openEvents(t, view.EventsURL+"&after="+strconv.FormatInt(clickStart, 10), nil)
		if got := again.until(t, 10*time.Second, "resumed event", func(streamEvent) bool { return true }); got[0].Seq != clickStart+1 {
			t.Fatalf("after resumed at %s", types(got))
		}
		again.cancel()

		// The same events over WebSocket.
		wctx, wcancel := context.WithTimeout(t.Context(), 20*time.Second)
		ws, _, err := websocket.Dial(wctx, view.EventsWSURL, nil) //nolint:bodyclose // Dial owns the upgrade response body.
		wcancel()
		if err != nil {
			t.Fatal(err)
		}
		rctx, rcancel := context.WithTimeout(t.Context(), 10*time.Second)
		_, msg, err := ws.Read(rctx)
		rcancel()
		var first streamEvent
		if err != nil || json.Unmarshal(msg, &first) != nil || first.Seq != list[0].Seq || first.Type != list[0].Type {
			t.Fatalf("ws first event %s %v", msg, err)
		}

		// Take control: a view token cannot; a control token can.
		controlPath := "/live/" + b.ID + "/control?live="
		f.json(t.Context(), "POST", controlPath+url.QueryEscape(view.Token), "", `{"holder":"human"}`).expect(t, 403, nil)
		f.json(t.Context(), "POST", controlPath+url.QueryEscape(ctl.Token), "", `{"holder":"robot"}`).expect(t, 400, nil)
		f.json(t.Context(), "POST", controlPath+url.QueryEscape(ctl.Token), "", `{"holder":"human","by":"Ana"}`).expect(t, 200, nil)
		var state struct{ Holder, By string }
		f.json(t.Context(), "GET", controlPath+url.QueryEscape(view.Token), "", "").expect(t, 200, &state)
		if state.Holder != "human" || state.By != "Ana" {
			t.Fatalf("control %+v", state)
		}
		events.until(t, 10*time.Second, "control.changed to human", isEvent("control.changed", map[string]any{"holder": "human", "by": "Ana", "previous": "agent"}))

		// While a person holds it, driving tools are refused at once, and
		// reading tools still work.
		start := time.Now()
		res = a.result("click", map[string]any{"selector": "p"})
		msgText, _ := text(res)
		sc, _ := res.StructuredContent.(map[string]any)
		if !res.IsError || sc["error"] != "human_in_control" || !strings.Contains(msgText, "wait_for_human") || time.Since(start) > 10*time.Second {
			t.Fatalf("click while a person holds control (%s): %s %v", time.Since(start), msgText, res.StructuredContent)
		}
		if ob, _ := res.Meta["openbase"].(map[string]any); ob["sessionId"] != b.ID {
			t.Fatalf("refused click _meta %v", res.Meta)
		}
		a.fail("navigate", map[string]any{"url": site + "/other"})
		if snap, _ := a.call("snapshot", nil); !strings.Contains(snap, "Welcome") {
			t.Fatalf("snapshot while a person holds control:\n%s", snap)
		}
		if s, _ := a.call("control_state", nil); !strings.Contains(s, "control: human (Ana") {
			t.Fatalf("control_state %s", s)
		}
		if s, _ := a.call("session_info", nil); !strings.Contains(s, "control: human") {
			t.Fatalf("session_info %s", s)
		}
		events.until(t, 10*time.Second, "refused step", isEvent("step.finished", map[string]any{"tool": "click", "errorCode": "human_in_control"}))

		// Give back: wait_for_human returns, and clicks work again.
		waited := make(chan string, 1)
		go func() {
			res := a.result("wait_for_human", map[string]any{"timeoutSeconds": 60})
			s, _ := text(res)
			waited <- s
		}()
		time.Sleep(1500 * time.Millisecond)
		f.json(t.Context(), "POST", "/v1/x/sessions/"+b.ID+"/control", f.key, `{"holder":"agent"}`).expect(t, 200, nil)
		select {
		case s := <-waited:
			if !strings.Contains(s, "gave control back") {
				t.Fatalf("wait_for_human: %s", s)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("wait_for_human did not return after give back")
		}
		events.until(t, 10*time.Second, "control.changed to agent", isEvent("control.changed", map[string]any{"holder": "agent", "previous": "human"}))
		a.call("click", map[string]any{"selector": "p"})
		if s, _ := a.call("control_state", nil); s != "control: agent" {
			t.Fatalf("control_state %s", s)
		}

		events.mu.Lock()
		all := slices.Clone(events.events)
		events.mu.Unlock()
		validateEvents(t, all)

		// Revoking the links closes the open streams within about a second.
		ws2ctx, ws2cancel := context.WithTimeout(t.Context(), 20*time.Second)
		ws2, _, err := websocket.Dial(ws2ctx, ctl.EventsWSURL, nil) //nolint:bodyclose // Dial owns the upgrade response body.
		ws2cancel()
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		revoked := time.Now()
		f.json(t.Context(), "POST", "/v1/x/sessions/"+b.ID+"/links/revoke", f.key, "").expect(t, 200, nil)
		if how := events.closed(1500 * time.Millisecond); how != "revoked" {
			t.Fatalf("SSE stream after revoke: %q after %s", how, time.Since(revoked))
		}
		if code := closeCode(t, ws, 1500*time.Millisecond); code != 4001 {
			t.Fatalf("ws close %d", code)
		}
		if code := closeCode(t, ws2, 1500*time.Millisecond); code != 4001 {
			t.Fatalf("control ws close %d", code)
		}
		t.Logf("streams closed %s after revoke", time.Since(revoked).Round(10*time.Millisecond))
		f.json(t.Context(), "GET", "/v1/x/sessions/"+b.ID+"/events?token="+url.QueryEscape(view.Token), "", "").expect(t, 401, nil)
		f.json(t.Context(), "POST", controlPath+url.QueryEscape(ctl.Token), "", `{"holder":"human"}`).expect(t, 401, nil)

		// An API-key stream sees the session end, then closes.
		last := all[len(all)-1].Seq
		end := openEvents(t, f.base+"/v1/x/sessions/"+b.ID+"/events?after="+strconv.FormatInt(last, 10), map[string]string{"X-BB-API-Key": f.key})
		f.release(t, f.key, b.ID)
		got := end.until(t, 30*time.Second, "session.ended", isEvent("session.ended", nil))
		validateEvents(t, got)
		if how := end.closed(5 * time.Second); how != "end" {
			t.Fatalf("stream after the session ended: %q", how)
		}
		f.json(t.Context(), "POST", path, f.key, `{}`).expect(t, 409, nil)
	})

	t.Run("passkey relay", func(t *testing.T) {
		// A session without the relay has no passkey endpoints.
		plain := f.create(t, f.key, `{}`)
		defer f.release(t, f.key, plain.ID)
		var pl embedLinks
		f.json(t.Context(), "POST", "/v1/x/sessions/"+plain.ID+"/embed-tokens", f.key, `{"scope":"control"}`).expect(t, 201, &pl)
		hdr := func(l embedLinks) map[string]string { return map[string]string{"X-OpenBase-Embed-Token": l.Token} }
		f.json(t.Context(), "POST", "/v1/x/sessions/"+plain.ID+"/control", f.key, `{"holder":"human"}`).expect(t, 200, nil)
		f.call(t.Context(), "GET", "/live/"+plain.ID+"/passkeys", "", nil, hdr(pl)).expect(t, 404, nil)

		b := f.create(t, f.key, `{"browserSettings":{"passkeys":true}}`)
		defer f.release(t, f.key, b.ID)
		path := "/v1/x/sessions/" + b.ID + "/embed-tokens"
		var view, ctl embedLinks
		f.json(t.Context(), "POST", path, f.key, `{"scope":"view"}`).expect(t, 201, &view)
		f.json(t.Context(), "POST", path, f.key, `{"scope":"control"}`).expect(t, 201, &ctl)
		list := "/live/" + b.ID + "/passkeys"
		// Only a control link, and only while a person holds control.
		f.call(t.Context(), "GET", list, "", nil, hdr(view)).expect(t, 403, nil)
		f.call(t.Context(), "GET", list, "", nil, hdr(ctl)).expect(t, 409, nil)
		f.call(t.Context(), "GET", list, "", nil, nil).expect(t, 401, nil)
		f.call(t.Context(), "GET", "/live/"+plain.ID+"/passkeys", "", nil, hdr(ctl)).expect(t, 401, nil)
		f.call(t.Context(), "POST", list+"/5", "", strings.NewReader(`{"decline":true}`), hdr(ctl)).expect(t, 409, nil)
		// The session's signing key is the agent's credential: it cannot
		// take control as a person, nor read or answer a request.
		sk := "?signingKey=" + url.QueryEscape(b.SigningKey)
		f.call(t.Context(), "POST", "/live/"+b.ID+"/control"+sk, "", strings.NewReader(`{"holder":"human","by":"Alice"}`), nil).expect(t, 403, nil)
		f.json(t.Context(), "POST", "/v1/x/sessions/"+b.ID+"/control", f.key, `{"holder":"human"}`).expect(t, 200, nil)
		f.call(t.Context(), "GET", list+sk, "", nil, nil).expect(t, 403, nil)
		f.call(t.Context(), "POST", list+"/5"+sk, "", strings.NewReader(`{"decline":true}`), nil).expect(t, 403, nil)
		// The session's browser runs the relay: nothing waits yet.
		var got struct{ Requests []map[string]any }
		f.call(t.Context(), "GET", list, "", nil, hdr(ctl)).expect(t, 200, &got)
		if got.Requests == nil || len(got.Requests) != 0 {
			t.Fatalf("requests %v", got.Requests)
		}
		f.call(t.Context(), "GET", list+"/5", "", nil, hdr(ctl)).expect(t, 410, nil)
		f.call(t.Context(), "POST", list+"/5", "", strings.NewReader(`{"decline":true}`), hdr(ctl)).expect(t, 410, nil)
		f.call(t.Context(), "POST", list+"/x", "", strings.NewReader(`{"decline":true}`), hdr(ctl)).expect(t, 404, nil)
		f.call(t.Context(), "POST", list+"/5", "", strings.NewReader(`{"decline":true,"response":{}}`), hdr(ctl)).expect(t, 400, nil)
		f.call(t.Context(), "POST", list+"/5", "", strings.NewReader(`{"response":{"id":"a"}}`), hdr(ctl)).expect(t, 410, nil)
		f.call(t.Context(), "OPTIONS", list+"/5", "", nil, map[string]string{"Origin": liveEmbedOrigin}).expect(t, 204, nil)
		f.json(t.Context(), "POST", "/v1/x/sessions/"+b.ID+"/control", f.key, `{"holder":"agent"}`).expect(t, 200, nil)
	})

	t.Run("an agent's live_view link is not a person", func(t *testing.T) {
		b := f.create(t, f.key, `{"browserSettings":{"passkeys":true,"safeActions":{"mode":"hold"}}}`)
		defer f.release(t, f.key, b.ID)
		a := connectHTTP(t, f, f.key)
		a.call("session_use", map[string]any{"sessionId": b.ID})
		out, _ := a.call("live_view", map[string]any{"sessionId": b.ID})
		var agentLink string
		for line := range strings.SplitSeq(out, "\n") {
			if l, ok := strings.CutPrefix(line, "watch and control: "); ok {
				agentLink = l
			}
		}
		u, err := url.Parse(agentLink)
		if err != nil || u.Query().Get("live") == "" {
			t.Fatalf("live_view gave no control link: %s", out)
		}
		live := "?live=" + url.QueryEscape(u.Query().Get("live"))
		base := "/live/" + b.ID
		var ctl embedLinks
		f.json(t.Context(), "POST", "/v1/x/sessions/"+b.ID+"/embed-tokens", f.key, `{"scope":"control"}`).expect(t, 201, &ctl)
		person := map[string]string{"X-OpenBase-Embed-Token": ctl.Token}
		holder := func(want string) {
			t.Helper()
			var c struct{ Holder string }
			f.json(t.Context(), "GET", "/v1/x/sessions/"+b.ID+"/control", f.key, "").expect(t, 200, &c)
			if c.Holder != want {
				t.Fatalf("holder %q, want %q", c.Holder, want)
			}
		}

		toAgent := func() {
			t.Helper()
			f.json(t.Context(), "POST", "/v1/x/sessions/"+b.ID+"/control", f.key, `{"holder":"agent"}`).expect(t, 200, nil)
		}

		t.Run("it still watches and sends input", func(t *testing.T) {
			f.json(t.Context(), "GET", base+"/pages"+live, "", "").expect(t, 200, nil)
			f.json(t.Context(), "GET", base+"/control"+live, "", "").expect(t, 200, nil)
			c := openLive(t, f, base+live)
			defer func() { _ = c.CloseNow() }()
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			if err := wsjson.Write(ctx, c, map[string]any{"id": 7, "method": "Input.dispatchKeyEvent", "params": map[string]any{"type": "keyDown", "key": "a"}}); err != nil {
				t.Fatal(err)
			}
			for {
				var reply struct {
					ID    int64
					Error *struct{ Message string }
				}
				if err := wsjson.Read(ctx, c, &reply); err != nil {
					t.Fatal(err)
				}
				if reply.ID == 7 {
					if reply.Error != nil {
						t.Fatalf("the agent's control link could not send input: %s", reply.Error.Message)
					}
					return
				}
			}
		})

		t.Run("it cannot take control as a person", func(t *testing.T) {
			defer toAgent()
			f.call(t.Context(), "POST", base+"/control"+live, "", strings.NewReader(`{"holder":"human","by":"Alice"}`), nil).expect(t, 403, nil)
			holder("agent")
			// The person's embed control link can.
			f.call(t.Context(), "POST", base+"/control", "", strings.NewReader(`{"holder":"human"}`), person).expect(t, 200, nil)
			holder("human")
			// The agent's link gives control back.
			f.call(t.Context(), "POST", base+"/control"+live, "", strings.NewReader(`{"holder":"agent"}`), nil).expect(t, 200, nil)
			holder("agent")
		})

		t.Run("it only watches while a person holds control", func(t *testing.T) {
			defer toAgent()
			agentView := openLive(t, f, base+live)
			defer func() { _ = agentView.CloseNow() }()
			personView := openLive(t, f, base+"?live="+url.QueryEscape(ctl.Token))
			defer func() { _ = personView.CloseNow() }()
			f.call(t.Context(), "POST", base+"/control", "", strings.NewReader(`{"holder":"human"}`), person).expect(t, 200, nil)
			holder("human")
			// The agent's link cannot drive the page the person is using:
			// no navigation to a sign-in page, no click on its passkey
			// button.
			for i, m := range []struct {
				method string
				params map[string]any
			}{
				{"Page.navigate", map[string]any{"url": site + "/login"}},
				{"Input.dispatchMouseEvent", map[string]any{"type": "mousePressed", "x": 10, "y": 10, "button": "left", "clickCount": 1}},
				{"Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": "a"}},
				{"Page.reload", map[string]any{}},
			} {
				if _, msg := cdpTry(t, agentView, 100+i, m.method, m.params, ""); !strings.HasPrefix(msg, "human_in_control") {
					t.Fatalf("the agent's link sent %s while a person holds control: %q", m.method, msg)
				}
			}
			// It still watches.
			if _, msg := cdpTry(t, agentView, 110, "Page.startScreencast", map[string]any{"format": "jpeg", "everyNthFrame": 30}, ""); msg != "" {
				t.Fatalf("the agent's link cannot watch while a person holds control: %s", msg)
			}
			_, _ = cdpTry(t, agentView, 111, "Page.stopScreencast", map[string]any{}, "")
			// The person's link drives it.
			if _, msg := cdpTry(t, personView, 112, "Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": "a"}, ""); msg != "" {
				t.Fatalf("the person's link could not send input: %s", msg)
			}
			// Back in the agent's turn, its link drives the page again.
			toAgent()
			time.Sleep(500 * time.Millisecond)
			if _, msg := cdpTry(t, agentView, 113, "Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": "a"}, ""); msg != "" {
				t.Fatalf("the agent's link could not send input in its turn: %s", msg)
			}
		})

		t.Run("it cannot read or answer passkey requests", func(t *testing.T) {
			defer toAgent()
			f.call(t.Context(), "POST", base+"/control", "", strings.NewReader(`{"holder":"human"}`), person).expect(t, 200, nil)
			holder("human")
			f.call(t.Context(), "GET", base+"/passkeys"+live, "", nil, nil).expect(t, 403, nil)
			f.call(t.Context(), "GET", base+"/passkeys/5"+live, "", nil, nil).expect(t, 403, nil)
			f.call(t.Context(), "POST", base+"/passkeys/5"+live, "", strings.NewReader(`{"response":{"id":"a"}}`), nil).expect(t, 403, nil)
			f.call(t.Context(), "POST", base+"/passkeys/5"+live, "", strings.NewReader(`{"decline":true}`), nil).expect(t, 403, nil)
			// The person's link reads and answers them.
			f.call(t.Context(), "GET", base+"/passkeys", "", nil, person).expect(t, 200, nil)
			f.call(t.Context(), "POST", base+"/passkeys/5", "", strings.NewReader(`{"decline":true}`), person).expect(t, 410, nil)
		})

		t.Run("it approves only what decide_action may", func(t *testing.T) {
			// mcpApprove is off: the agent's link may reject but not approve;
			// the person's link may approve.
			var acts struct{ CanDecide, CanApprove bool }
			f.json(t.Context(), "GET", base+"/actions"+live, "", "").expect(t, 200, &acts)
			if !acts.CanDecide || acts.CanApprove {
				t.Errorf("agent link actions panel %+v", acts)
			}
			f.json(t.Context(), "POST", base+"/actions/x/approve"+live, "", "{}").expect(t, 403, nil)
			f.json(t.Context(), "POST", base+"/actions/x/reject"+live, "", "{}").expect(t, 404, nil)
			f.call(t.Context(), "POST", base+"/actions/x/approve", "", strings.NewReader("{}"), person).expect(t, 404, nil)
		})
	})

	t.Run("hand-over limits", func(t *testing.T) {
		b := f.create(t, f.key, `{}`)
		defer f.release(t, f.key, b.ID)
		path := "/v1/x/sessions/" + b.ID + "/embed-tokens"
		control := func(holder string) {
			t.Helper()
			f.json(t.Context(), "POST", "/v1/x/sessions/"+b.ID+"/control", f.key, `{"holder":"`+holder+`"}`).expect(t, 200, nil)
		}

		// Streams past the per-token cap are refused with 429.
		var view embedLinks
		f.json(t.Context(), "POST", path, f.key, `{"scope":"view"}`).expect(t, 201, &view)
		var open []*eventStream
		for range 4 {
			open = append(open, openEvents(t, view.EventsURL, nil))
		}
		f.call(t.Context(), "GET", "/v1/x/sessions/"+b.ID+"/events", "", nil, map[string]string{"X-OpenBase-Embed-Token": view.Token}).expect(t, 429, nil)
		open[0].cancel()
		time.Sleep(time.Second)
		open = append(open, openEvents(t, f.base+"/v1/x/sessions/"+b.ID+"/events", map[string]string{"X-OpenBase-Embed-Token": view.Token}))
		for _, s := range open {
			s.cancel()
		}

		// A CDP client on the gateway cannot act while a person holds
		// control; reading still works.
		c := dial(t, b.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		control("human")
		time.Sleep(500 * time.Millisecond)
		cdp(t, c, "Target.getTargets", map[string]any{}, "", nil)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := wsjson.Write(ctx, c, map[string]any{"id": 42, "method": "Target.createTarget", "params": map[string]any{"url": "about:blank"}}); err != nil {
			t.Fatal(err)
		}
		for {
			var reply struct {
				ID    int
				Error *struct{ Message string }
			}
			if err := wsjson.Read(ctx, c, &reply); err != nil {
				t.Fatal(err)
			}
			if reply.ID != 42 {
				continue
			}
			if reply.Error == nil || !strings.HasPrefix(reply.Error.Message, "human_in_control") {
				t.Fatalf("Target.createTarget while a person holds control: %+v", reply)
			}
			break
		}
		// Nor run code in the page, rewrite what the network returns or
		// attach to a target, nor hide an acting command behind a second
		// "Method" key that only a case-insensitive reader would take.
		var targets struct {
			TargetInfos []struct{ TargetID, Type string }
		}
		cdp(t, c, "Target.getTargets", map[string]any{}, "", &targets)
		page := ""
		for _, ti := range targets.TargetInfos {
			if ti.Type == "page" {
				page = ti.TargetID
			}
		}
		gated := []struct {
			method string
			params map[string]any
		}{
			{"Fetch.enable", map[string]any{"patterns": []map[string]any{{"urlPattern": "*openbase-test-matches-nothing*"}}}},
			{"Fetch.fulfillRequest", map[string]any{"requestId": "1", "responseCode": 200}},
			{"Target.attachToTarget", map[string]any{"targetId": page, "flatten": true}},
			{"Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": "document.title = 'x'"}},
			{"Debugger.setScriptSource", map[string]any{"scriptId": "1", "scriptSource": "x"}},
			{"Debugger.evaluateOnCallFrame", map[string]any{"callFrameId": "1", "expression": "1"}},
		}
		for i, g := range gated {
			if _, msg := cdpTry(t, c, 200+i, g.method, g.params, ""); !strings.HasPrefix(msg, "human_in_control") {
				t.Fatalf("%s while a person holds control: %q", g.method, msg)
			}
		}
		if msg := rawTry(t, c, 230, `{"id":230,"method":"Target.createTarget","Method":"Target.getTargets","params":{"url":"about:blank"}}`); !strings.HasPrefix(msg, "human_in_control") {
			t.Fatalf("Target.createTarget behind a second Method key while a person holds control: %q", msg)
		}
		control("agent")
		time.Sleep(500 * time.Millisecond)
		cdp(t, c, "Target.createTarget", map[string]any{"url": "about:blank"}, "", nil)
		// In the agent's turn they reach the browser (which may still
		// refuse a made-up request or script id).
		for i, g := range gated {
			if _, msg := cdpTry(t, c, 240+i, g.method, g.params, ""); strings.HasPrefix(msg, "human_in_control") {
				t.Fatalf("%s refused in the agent's turn: %q", g.method, msg)
			}
		}
		cdp(t, c, "Fetch.disable", map[string]any{}, "", nil)

		// A person taking control stops a long driving call at its next
		// step, with human_in_control.
		a := connectHTTP(t, f, f.key)
		a.call("session_use", map[string]any{"sessionId": b.ID})
		done := make(chan *sdk.CallToolResult, 1)
		go func() { done <- a.result("navigate", map[string]any{"url": site + "/?slow=20"}) }()
		time.Sleep(2 * time.Second)
		control("human")
		took := time.Now()
		select {
		case res := <-done:
			sc, _ := res.StructuredContent.(map[string]any)
			if !res.IsError || sc["error"] != "human_in_control" {
				s, _ := text(res)
				t.Fatalf("navigate after a person took control: %s %v", s, res.StructuredContent)
			}
			t.Logf("navigate stopped %s after the person took control", time.Since(took).Round(10*time.Millisecond))
		case <-time.After(8 * time.Second):
			t.Fatal("navigate kept running after a person took control")
		}
		control("agent")

		// A 30 s control token stops taking control after 30 s, however
		// often it is renewed.
		var short embedLinks
		f.json(t.Context(), "POST", path, f.key, `{"scope":"control","ttlSeconds":30}`).expect(t, 201, &short)
		minted := time.Now()
		tok := short.Token
		live := "/live/" + b.ID
		take := func(token string) int {
			r := f.call(t.Context(), "POST", live+"/control", "", strings.NewReader(`{"holder":"human"}`),
				map[string]string{"Content-Type": "application/json", "X-OpenBase-Embed-Token": token})
			if r.err != nil {
				t.Fatal(r.err)
			}
			return r.status
		}
		stream := openEvents(t, f.base+"/v1/x/sessions/"+b.ID+"/events", map[string]string{"X-OpenBase-Embed-Token": tok})
		for time.Since(minted) < 28*time.Second {
			r := f.call(t.Context(), "GET", live+"/pages", "", nil, map[string]string{"X-OpenBase-Embed-Token": tok})
			r.expect(t, 200, nil)
			renewed := r.header.Get("X-OpenBase-Live")
			if renewed == "" {
				t.Fatal("no renewed token")
			}
			tok = renewed
			if code := take(tok); code != 200 {
				t.Fatalf("renewed token take control: HTTP %d", code)
			}
			control("agent")
			time.Sleep(4 * time.Second)
		}
		time.Sleep(time.Until(minted.Add(32 * time.Second)))
		if code := take(tok); code != 401 {
			t.Fatalf("a renewed 30 s token took control after %s: HTTP %d", time.Since(minted).Round(time.Second), code)
		}
		f.call(t.Context(), "GET", live+"/pages", "", nil, map[string]string{"X-OpenBase-Embed-Token": tok}).expect(t, 401, nil)
		if how := stream.closed(3 * time.Second); how != "expired" {
			t.Fatalf("a 30 s token's stream after 32 s: %q", how)
		}
	})

	t.Run("connected accounts", func(t *testing.T) {
		f.json(t.Context(), "POST", "/v1/x/accounts/connect", f.key, `{"url":"ftp://x"}`).expect(t, 400, nil)
		f.json(t.Context(), "POST", "/v1/x/accounts/connect", f.key, `{}`).expect(t, 400, nil)
		f.json(t.Context(), "POST", "/v1/x/accounts/connect", "", `{"url":"https://a.test"}`).expect(t, 401, nil)
		var c struct {
			ConnectID, SessionID, ContextID, URL, Status, Token, ViewerURL, EventsURL, HandoffURL, DoneURL string
			Domains                                                                                        []string
			CreatedContext                                                                                 bool
		}
		f.json(t.Context(), "POST", "/v1/x/accounts/connect", f.key, `{"url":"`+site+`/login","name":"fixture"}`).expect(t, 201, &c)
		if c.ConnectID == "" || c.Status != "pending" || !c.CreatedContext || c.Token == "" || !strings.HasPrefix(c.ViewerURL, f.base+"/live/"+c.SessionID) || c.DoneURL == "" {
			t.Fatalf("connect %+v", c)
		}
		events := openEvents(t, c.EventsURL, nil)
		// The person sees the sign-in page in the viewer. The fixture signs
		// in on every page view, as a site does after the person submits
		// its form.
		f.json(t.Context(), "GET", "/live/"+c.SessionID+"/pages?live="+url.QueryEscape(c.Token), "", "").expect(t, 200, nil)
		var view embedLinks
		f.json(t.Context(), "POST", "/v1/x/sessions/"+c.SessionID+"/embed-tokens", f.key, `{"scope":"view"}`).expect(t, 201, &view)
		f.json(t.Context(), "POST", "/v1/x/accounts/connect/"+c.ConnectID+"/done?token="+url.QueryEscape(view.Token), "", `{}`).expect(t, 403, nil)
		// The agent's live_view link sends input, but finishing or
		// abandoning the person's sign-in is the person's.
		agentTok := agentLiveToken(t, f, c.SessionID)
		f.json(t.Context(), "POST", "/v1/x/accounts/connect/"+c.ConnectID+"/done?token="+url.QueryEscape(agentTok), "", `{}`).expect(t, 403, nil)
		f.json(t.Context(), "POST", "/v1/x/accounts/connect/"+c.ConnectID+"/cancel?token="+url.QueryEscape(agentTok), "", "").expect(t, 403, nil)
		f.json(t.Context(), "GET", "/v1/x/accounts/connect/"+c.ConnectID+"?token="+url.QueryEscape(agentTok), "", "").expect(t, 200, nil)
		f.json(t.Context(), "GET", "/v1/x/accounts/connect/"+c.ConnectID, f.otherKey, "").expect(t, 404, nil)
		u, _ := url.Parse(c.DoneURL)
		done := f.json(t.Context(), "POST", u.Path+"?"+u.RawQuery, "", `{}`)
		done.expect(t, 200, nil)
		t.Logf("done: %s", done.data)
		list := events.until(t, 3*time.Minute, "account.connected", isEvent("account.connected", nil))
		validateEvents(t, list)
		if how := events.closed(5 * time.Second); how != "end" {
			t.Fatalf("stream after the sign-in: %q", how)
		}
		var st struct {
			Status, ContextID string
			Domains           []string
		}
		f.json(t.Context(), "GET", "/v1/x/accounts/connect/"+c.ConnectID, f.key, "").expect(t, 200, &st)
		if st.Status != "connected" || !slices.Contains(st.Domains, siteHost) {
			t.Fatalf("connect state %+v", st)
		}
		if got := browserCookies(t, f, c.ContextID); got[siteHost+"/sid"] != "signed-in-by-human" {
			t.Fatalf("a session with the context is not signed in: %v", got)
		}
		r := f.json(t.Context(), "GET", "/v1/x/accounts", f.key, "")
		var accounts struct {
			Data []struct {
				ContextID string
				Name      string
				Domains   []string
			}
		}
		r.expect(t, 200, &accounts)
		if len(accounts.Data) != 1 || accounts.Data[0].ContextID != c.ContextID || accounts.Data[0].Name != "fixture" || !slices.Contains(accounts.Data[0].Domains, siteHost) {
			t.Fatalf("accounts %s", r.data)
		}
		if strings.Contains(string(r.data), "signed-in-by-human") {
			t.Fatal("the accounts list shows a cookie value")
		}
		a := connectHTTP(t, f, f.key)
		if s, _ := a.call("accounts_list", nil); !strings.Contains(s, c.ContextID) || !strings.Contains(s, siteHost) {
			t.Fatalf("accounts_list %s", s)
		}
		f.json(t.Context(), "GET", "/v1/x/accounts", f.otherKey, "").expect(t, 200, &accounts)
		if len(accounts.Data) != 0 {
			t.Fatal("another project sees the account")
		}
		f.json(t.Context(), "DELETE", "/v1/x/accounts/"+c.ContextID, f.otherKey, "").expect(t, 404, nil)
		f.call(t.Context(), "DELETE", "/v1/x/accounts/"+c.ContextID, f.key, nil, nil).expect(t, 204, nil)
		f.json(t.Context(), "GET", "/v1/x/accounts", f.key, "").expect(t, 200, &accounts)
		if len(accounts.Data) != 0 {
			t.Fatalf("deleted account listed: %+v", accounts.Data)
		}
		if l := f.contexts(t, f.key, "?name=fixture"); len(l) != 0 {
			t.Fatalf("the deleted account's context remains: %+v", l)
		}

		// A cancelled sign-in saves nothing and removes the context it made.
		f.json(t.Context(), "POST", "/v1/x/accounts/connect", f.key, `{"url":"`+site+`/","name":"cancelled"}`).expect(t, 201, &c)
		events = openEvents(t, c.EventsURL, nil)
		f.json(t.Context(), "POST", "/v1/x/accounts/connect/"+c.ConnectID+"/cancel", f.key, "").expect(t, 200, &st)
		if st.Status != "cancelled" {
			t.Fatalf("cancel %+v", st)
		}
		validateEvents(t, events.until(t, 30*time.Second, "account.cancelled", isEvent("account.cancelled", nil)))
		deadline := time.Now().Add(60 * time.Second)
		for len(f.contexts(t, f.key, "?name=cancelled")) != 0 {
			if time.Now().After(deadline) {
				t.Fatal("a cancelled sign-in left its context")
			}
			time.Sleep(time.Second)
		}
	})
}

// agentLiveToken returns the live token of the control link the MCP
// live_view tool gives the agent for session.
func agentLiveToken(t *testing.T, f *stack, session string) string {
	t.Helper()
	a := connectHTTP(t, f, f.key)
	a.call("session_use", map[string]any{"sessionId": session, "force": true})
	out, _ := a.call("live_view", map[string]any{"sessionId": session})
	for line := range strings.SplitSeq(out, "\n") {
		if l, ok := strings.CutPrefix(line, "watch and control: "); ok {
			if u, err := url.Parse(l); err == nil && u.Query().Get("live") != "" {
				return u.Query().Get("live")
			}
		}
	}
	t.Fatalf("live_view gave no control link: %s", out)
	return ""
}

// rawTry sends raw, a CDP command as written, and returns the error
// message of the reply to id ("" when it succeeded).
func rawTry(t *testing.T, c *websocket.Conn, id int, raw string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageText, []byte(raw)); err != nil {
		t.Fatal(err)
	}
	for {
		var reply struct {
			ID    int
			Error *struct{ Message string }
		}
		if err := wsjson.Read(ctx, c, &reply); err != nil {
			t.Fatal(err)
		}
		if reply.ID != id {
			continue
		}
		if reply.Error == nil {
			return ""
		}
		return reply.Error.Message
	}
}
