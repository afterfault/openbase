// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// eventSchema loads spec/events/<type>.schema.json.
func eventSchema(t *testing.T, typ string) *jsonschema.Resolved {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "spec", "events", typ+".schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("%s: %v", typ, err)
	}
	rs, err := s.Resolve(nil)
	if err != nil {
		t.Fatalf("%s: %v", typ, err)
	}
	return rs
}

func TestEveryEventTypeHasASchema(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "spec", "events", "*.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var have []string
	for _, f := range files {
		have = append(have, strings.TrimSuffix(filepath.Base(f), ".schema.json"))
	}
	want := slices.Clone(EventTypes)
	slices.Sort(want)
	slices.Sort(have)
	if !slices.Equal(have, want) {
		t.Fatalf("schemas %v, event types %v", have, want)
	}
	for _, typ := range EventTypes {
		eventSchema(t, typ)
	}
}

func TestEventSchemaChecksTheEnvelope(t *testing.T) {
	rs := eventSchema(t, EventPointer)
	ok := map[string]any{"v": 1, "seq": 3, "type": "pointer", "time": "2026-11-30T10:00:00Z", "sessionId": "s",
		"data": map[string]any{"tab": "t1", "action": "click", "x": 10.5, "y": 20}}
	if err := rs.Validate(ok); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(m map[string]any){
		"version":  func(m map[string]any) { m["v"] = 2 },
		"type":     func(m map[string]any) { m["type"] = "navigation" },
		"seq":      func(m map[string]any) { m["seq"] = 0 },
		"action":   func(m map[string]any) { m["data"].(map[string]any)["action"] = "teleport" },
		"no data":  func(m map[string]any) { delete(m, "data") },
		"no x":     func(m map[string]any) { delete(m["data"].(map[string]any), "x") },
		"stranger": func(m map[string]any) { m["extra"] = true },
	} {
		raw, _ := json.Marshal(ok)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		change(m)
		if rs.Validate(m) == nil {
			t.Errorf("%s: an invalid event validated", name)
		}
	}
}

func TestResumeFrom(t *testing.T) {
	r := httptest.NewRequest("GET", "/v1/x/sessions/x/events?after=4", nil)
	if n, err := resumeFrom(r); err != nil || n != 4 {
		t.Fatalf("after: %d %v", n, err)
	}
	r.Header.Set("Last-Event-ID", "9")
	if n, err := resumeFrom(r); err != nil || n != 9 {
		t.Fatalf("Last-Event-ID wins: %d %v", n, err)
	}
	for _, bad := range []string{"-1", "x", "1.5"} {
		r := httptest.NewRequest("GET", "/e?after="+bad, nil)
		if _, err := resumeFrom(r); err == nil {
			t.Errorf("after=%s accepted", bad)
		}
	}
	if n, err := resumeFrom(httptest.NewRequest("GET", "/e", nil)); err != nil || n != 0 {
		t.Fatalf("default: %d %v", n, err)
	}
}

func TestReadControl(t *testing.T) {
	for body, ok := range map[string]bool{
		`{"holder":"human","by":"Ana"}`:  true,
		`{"holder":"agent"}`:             true,
		`{"holder":"robot"}`:             false,
		`{}`:                             false,
		``:                               false,
		`{"holder":"human","by":"a\nb"}`: false,
		`{"holder":"human","by":"` + strings.Repeat("x", 65) + `"}`: false,
	} {
		_, err := readControl(httptest.NewRequest("POST", "/c", strings.NewReader(body)))
		if (err == nil) != ok {
			t.Errorf("%q: err %v", body, err)
		}
	}
}

func TestTerminalEvents(t *testing.T) {
	if !terminal(EventEnded, false) || terminal(EventEnded, true) || !terminal(EventAccountDone, true) || terminal(EventStepFinished, false) {
		t.Fatal("terminal events")
	}
}

func TestEmbedTokenScopes(t *testing.T) {
	a := &API{cfg: config.Config{PublicURL: "https://ob.test", SecretKey: "secret-key-value"}, signer: auth.NewSigner("secret-key-value")}
	rec := store.Session{ID: "7f9c1b3e-0000-4000-8000-000000000001", LinkEpoch: 3, Status: store.Running}
	for _, control := range []bool{false, true} {
		l := a.Embed(rec, control, 5*time.Minute)
		scope := map[bool]string{false: "view", true: "control"}[control]
		if l.Scope != scope || l.SessionID != rec.ID {
			t.Fatalf("links %+v", l)
		}
		got, ok := a.signer.VerifyLiveGrant(rec.ID, l.Token, rec.LinkEpoch, time.Now())
		if !ok || got.Control != control || got.Person != control {
			t.Fatalf("%s token: ok %v grant %+v", scope, ok, got)
		}
		// Revoking links bumps the epoch, which retires every token.
		if _, ok := a.signer.VerifyLiveGrant(rec.ID, l.Token, rec.LinkEpoch+1, time.Now()); ok {
			t.Fatal("a token outlived its epoch")
		}
		if _, ok := a.signer.VerifyLiveGrant(rec.ID, l.Token, rec.LinkEpoch, time.Now().Add(6*time.Minute)); ok {
			t.Fatal("a token outlived its ttl")
		}
		raw, _ := json.Marshal(l)
		for _, leak := range []string{"secret-key-value", "signingKey", "connect", "cdp", "devtools"} {
			if strings.Contains(strings.ToLower(string(raw)), strings.ToLower(leak)) {
				t.Fatalf("embed links carry %q: %s", leak, raw)
			}
		}
		for _, u := range []string{l.ViewerURL, l.EventsURL, l.EventsWSURL} {
			if _, err := url.Parse(u); err != nil || !strings.Contains(u, rec.ID) {
				t.Fatalf("link %q", u)
			}
		}
		if !strings.HasPrefix(l.EventsWSURL, "wss://ob.test/v1/x/sessions/"+rec.ID+"/events/ws?token=") {
			t.Fatalf("ws link %q", l.EventsWSURL)
		}
	}
}

func TestRenewalStopsAtTheMintedLifetime(t *testing.T) {
	a := &API{cfg: config.Config{PublicURL: "https://ob.test"}, signer: auth.NewSigner("secret-key-value")}
	rec := store.Session{ID: "7f9c1b3e-0000-4000-8000-000000000002", LinkEpoch: 1, Status: store.Running}
	l := a.Embed(rec, true, 30*time.Second)
	g, ok := a.signer.VerifyLiveGrant(rec.ID, l.Token, rec.LinkEpoch, time.Now())
	if !ok || g.Until > time.Now().Add(31*time.Second).Unix() {
		t.Fatalf("embed token lifetime %+v", g)
	}
	// Renewing again and again never passes the minted 30 s.
	tok := l.Token
	for range 5 {
		g, ok := a.signer.VerifyLiveGrant(rec.ID, tok, rec.LinkEpoch, time.Now())
		if !ok {
			t.Fatal("renewed token does not verify")
		}
		tok = a.renewedLive(rec.ID, liveAccess{input: g.Control, link: true, epoch: rec.LinkEpoch, until: g.Until})
		next, ok := a.signer.VerifyLiveGrant(rec.ID, tok, rec.LinkEpoch, time.Now())
		if !ok || !next.Control || next.Expires > g.Until || next.Until != g.Until {
			t.Fatalf("renewal %+v of %+v", next, g)
		}
	}
	if _, ok := a.signer.VerifyLiveGrant(rec.ID, tok, rec.LinkEpoch, time.Now().Add(32*time.Second)); ok {
		t.Fatal("a renewed token outlived the 30 s it was minted with")
	}
	// A live link renews for 15 min at a time, up to liveLinkMaxAge.
	u, _ := url.Parse(a.liveLink(rec, auth.LiveView, ""))
	g, ok = a.signer.VerifyLiveGrant(rec.ID, u.Query().Get("live"), rec.LinkEpoch, time.Now())
	if !ok || time.Until(time.Unix(g.Expires, 0)) > liveLinkTTL || time.Until(time.Unix(g.Until, 0)) < liveLinkMaxAge-time.Minute {
		t.Fatalf("live link grant %+v", g)
	}
}

// An embed token minted with an explicit ttl is never renewed past it, however
// long the ttl, and its lifetime cannot be edited in the token; only a live
// link minted without a ttl renews up to liveLinkMaxAge.
func TestExplicitTTLIsTheRenewalLimit(t *testing.T) {
	a := &API{cfg: config.Config{PublicURL: "https://ob.test"}, signer: auth.NewSigner("secret-key-value")}
	rec := store.Session{ID: "7f9c1b3e-0000-4000-8000-000000000003", LinkEpoch: 2, Status: store.Running}
	for _, ttl := range []time.Duration{embedTTLMin * time.Second, 20 * time.Minute, 2 * time.Hour, embedTTLMax * time.Second} {
		minted := time.Now()
		l := a.Embed(rec, true, ttl)
		g, ok := a.signer.VerifyLiveGrant(rec.ID, l.Token, rec.LinkEpoch, minted)
		if !ok || g.Until > minted.Add(ttl).Unix()+1 || g.Expires != g.Until {
			t.Fatalf("ttl %s: minted grant %+v", ttl, g)
		}
		renewed := a.renewedLive(rec.ID, liveAccess{input: g.Control, link: true, epoch: rec.LinkEpoch, until: g.Until})
		next, ok := a.signer.VerifyLiveGrant(rec.ID, renewed, rec.LinkEpoch, time.Now())
		if !ok || next.Until != g.Until || next.Expires > g.Until {
			t.Fatalf("ttl %s: renewed grant %+v of %+v", ttl, next, g)
		}
		if _, ok := a.signer.VerifyLiveGrant(rec.ID, renewed, rec.LinkEpoch, time.Unix(g.Until+1, 0)); ok {
			t.Fatalf("ttl %s: renewed token works past its ttl", ttl)
		}
		// Raising the lifetime inside the token breaks its signature.
		parts := strings.Split(l.Token, ".")
		if len(parts) != 4 {
			t.Fatalf("token shape %q", l.Token)
		}
		parts[2] = strconv.FormatInt(g.Until+int64(liveLinkMaxAge/time.Second), 10)
		if _, ok := a.signer.VerifyLiveGrant(rec.ID, strings.Join(parts, "."), rec.LinkEpoch, minted); ok {
			t.Fatalf("ttl %s: a token with an edited lifetime verifies", ttl)
		}
	}
	u, _ := url.Parse(a.liveLink(rec, auth.LivePerson, ""))
	g, ok := a.signer.VerifyLiveGrant(rec.ID, u.Query().Get("live"), rec.LinkEpoch, time.Now())
	if !ok || time.Until(time.Unix(g.Until, 0)) < liveLinkMaxAge-time.Minute {
		t.Fatalf("a live link without a ttl renews only to %s", time.Unix(g.Until, 0))
	}
}

// The control link the MCP live_view tool hands the agent sends input but
// never acts as the person, and an open view renewing it keeps it so; the
// links minted for a person (embed control tokens, the API's debug links)
// do act as the person.
func TestAgentLinksAreNotAPerson(t *testing.T) {
	a := &API{cfg: config.Config{PublicURL: "https://ob.test"}, signer: auth.NewSigner("secret-key-value")}
	rec := store.Session{ID: "7f9c1b3e-0000-4000-8000-000000000004", LinkEpoch: 1, Status: store.Running}
	grant := func(link string) auth.LiveGrant {
		t.Helper()
		u, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		g, ok := a.signer.VerifyLiveGrant(rec.ID, u.Query().Get("live"), rec.LinkEpoch, time.Now())
		if !ok {
			t.Fatalf("link %s does not verify", link)
		}
		return g
	}
	_, watch, control := a.Links(rec)
	if g := grant(watch); g.Control || g.Person {
		t.Fatalf("live_view watch link %+v", g)
	}
	g := grant(control)
	if !g.Control || g.Person || g.Scope != auth.LiveAgent {
		t.Fatalf("live_view control link %+v: want input without person authority", g)
	}
	access := liveAccess{input: g.Control, person: g.Person, link: true, epoch: rec.LinkEpoch, until: g.Until}
	if !access.agentLink() {
		t.Fatal("a live_view control link is not seen as the agent's")
	}
	renewed, ok := a.signer.VerifyLiveGrant(rec.ID, a.renewedLive(rec.ID, access), rec.LinkEpoch, time.Now())
	if !ok || !renewed.Control || renewed.Person {
		t.Fatalf("renewing an agent link gave %+v", renewed)
	}
	for name, l := range map[string]string{"embed control token": a.Embed(rec, true, time.Minute).ViewerURL, "debug control link": a.liveLink(rec, auth.LivePerson, "")} {
		g := grant(l)
		access := liveAccess{input: g.Control, person: g.Person, link: true, epoch: rec.LinkEpoch, until: g.Until}
		if !g.Person || access.agentLink() {
			t.Fatalf("%s %+v is not a person's", name, g)
		}
		if r, _ := a.signer.VerifyLiveGrant(rec.ID, a.renewedLive(rec.ID, access), rec.LinkEpoch, time.Now()); !r.Person {
			t.Fatalf("renewing the %s dropped the person scope", name)
		}
	}
	if (liveAccess{input: true, key: true}).agentLink() || !(liveAccess{input: true, person: true, hand: &store.Handoff{}}).person {
		t.Fatal("the signing key and handoff links have their own rules")
	}
}

// TestAgentLinkCannotFinishThePersonsSignIn: pressing Done on, or
// cancelling, a connected-account sign-in is the person's: an agent's
// live_view link (which may send input) and a watch link are refused; the
// sign-in's own control token and an embed control token work.
func TestAgentLinkCannotFinishThePersonsSignIn(t *testing.T) {
	a := &API{cfg: config.Config{PublicURL: "https://ob.test"}, signer: auth.NewSigner("secret-key-value")}
	rec := store.Session{ID: "7f9c1b3e-0000-4000-8000-000000000005", LinkEpoch: 3, Status: store.Running}
	exp := time.Now().Add(time.Minute).Unix()
	tok := func(s auth.LiveScope) string { return a.signer.LiveToken(rec.ID, rec.LinkEpoch, exp, s) }
	for name, c := range map[string]struct {
		token          string
		change, status int
	}{
		"agent link":  {tok(auth.LiveAgent), http.StatusForbidden, 0},
		"watch link":  {tok(auth.LiveView), http.StatusForbidden, 0},
		"person link": {tok(auth.LivePerson), 0, 0},
		"other epoch": {a.signer.LiveToken(rec.ID, rec.LinkEpoch+1, exp, auth.LivePerson), http.StatusUnauthorized, http.StatusUnauthorized},
	} {
		code := func(change bool) int {
			err := a.connectLink(rec.ID, c.token, rec.LinkEpoch, change)
			var p problem
			switch {
			case err == nil:
				return 0
			case errors.As(err, &p):
				return p.code
			case errors.Is(err, contract.ErrUnauthorized):
				return http.StatusUnauthorized
			}
			t.Fatalf("%s: %v", name, err)
			return -1
		}
		if got := code(true); got != c.change {
			t.Errorf("%s: Done/cancel gave %d, want %d", name, got, c.change)
		}
		if got := code(false); got != c.status {
			t.Errorf("%s: reading the sign-in gave %d, want %d", name, got, c.status)
		}
	}
}

// A link the agent minted approves a held action only where the agent's
// own decide_action could (safeActions.mcpApprove); a person's link always
// may.
func TestAgentLinkApprovesOnlyWhatTheAgentMay(t *testing.T) {
	agent := liveAccess{input: true, link: true}
	person := liveAccess{input: true, person: true, link: true}
	off := store.Session{Observe: store.ObserveOptions{SafeActions: &contract.SafeActions{Mode: "hold"}}}
	on := store.Session{Observe: store.ObserveOptions{SafeActions: &contract.SafeActions{Mode: "hold", MCPApprove: true}}}
	if !agentApproveOff(off, agent) || agentApproveOff(on, agent) || agentApproveOff(off, person) || agentApproveOff(off, liveAccess{input: true, key: true}) {
		t.Fatal("agentApproveOff")
	}
}

func TestLinkTokenSources(t *testing.T) {
	r := httptest.NewRequest("GET", "/e?token=q", nil)
	if linkToken(r, "token") != "q" {
		t.Fatal("query")
	}
	r = httptest.NewRequest("GET", "/e", nil)
	r.Header.Set(embedHeader, "h")
	if linkToken(r, "token") != "h" {
		t.Fatal("header")
	}
	r = httptest.NewRequest("GET", "/e", nil)
	r.Header.Set("Sec-WebSocket-Protocol", liveSubprotocol+", "+tokenSubprotocol+"1.c.2.ab")
	if linkToken(r, "live") != "1.c.2.ab" {
		t.Fatal("subprotocol")
	}
	if linkToken(httptest.NewRequest("GET", "/e", nil), "token") != "" {
		t.Fatal("none")
	}
}

func TestStreamCaps(t *testing.T) {
	a := &API{cfg: config.Config{EventStreamsPerSession: 3, EventStreamsPerToken: 2}}
	var releases []func()
	for i := range 2 {
		rel, ok := a.openStream("s", "tok")
		if !ok {
			t.Fatalf("stream %d refused", i)
		}
		releases = append(releases, rel)
	}
	if _, ok := a.openStream("s", "tok"); ok {
		t.Fatal("a third stream on one token opened")
	}
	rel, ok := a.openStream("s", "other")
	if !ok {
		t.Fatal("another token's stream refused")
	}
	if _, ok := a.openStream("s", ""); ok {
		t.Fatal("a fourth stream on one session opened")
	}
	if _, ok := a.openStream("t", "x"); !ok {
		t.Fatal("another session's stream refused")
	}
	rel()
	releases[0]()
	if _, ok := a.openStream("s", "tok"); !ok {
		t.Fatal("a released stream still counts")
	}
	if code, _ := Problem(errTooManyStreams); code != http.StatusTooManyRequests {
		t.Fatalf("refusal is %d", code)
	}
}

// deadlineWriter records the write deadline in force at each write.
type deadlineWriter struct {
	httptest.ResponseRecorder
	deadline time.Time
	at       []time.Time
}

func (d *deadlineWriter) SetWriteDeadline(t time.Time) error { d.deadline = t; return nil }
func (d *deadlineWriter) Write(p []byte) (int, error) {
	d.at = append(d.at, d.deadline)
	return d.ResponseRecorder.Write(p)
}
func (d *deadlineWriter) WriteString(s string) (int, error) { return d.Write([]byte(s)) }

func TestSSEWritesHaveADeadline(t *testing.T) {
	d := &deadlineWriter{ResponseRecorder: *httptest.NewRecorder()}
	rc := http.NewResponseController(d)
	for range 3 {
		if err := sseWrite(d, rc, ": ping\n\n"); err != nil {
			t.Fatal(err)
		}
	}
	for i, dl := range d.at {
		if left := time.Until(dl); left <= 0 || left > eventWriteTimeout {
			t.Fatalf("write %d had deadline %v (in %v)", i, dl, left)
		}
	}
	if len(d.at) != 3 {
		t.Fatalf("writes %d", len(d.at))
	}
}
