// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/navpolicy"
	"github.com/afterfault/openbase/internal/resmap"
	"github.com/afterfault/openbase/internal/safeaction"
)

// safeRig is an interceptor in safe-action mode on a fake browser with one
// attached page, S1.
type safeRig struct {
	f       *fakeCDP
	h       *safeHold
	mu      sync.Mutex
	reports []contract.ActionReport
}

func newSafeRig(t *testing.T, cfg contract.SafeActions, nav *contract.NavigationPolicy, pin *pinned) *safeRig {
	t.Helper()
	return newSignedSafeRig(t, cfg, nav, pin, nil)
}

// newSignedSafeRig is newSafeRig with Web Bot Auth signing in the same
// interceptor.
func newSignedSafeRig(t *testing.T, cfg contract.SafeActions, nav *contract.NavigationPolicy, pin *pinned, sign *botSigner) *safeRig {
	t.Helper()
	f := newFakeCDP(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st := newState(config.Agent{ID: "ses_safe", Token: "tok"}, t.TempDir())
	h, err := newSafeHold(ctx, st, &cfg)
	if err != nil || h == nil {
		t.Fatalf("hold: %v", err)
	}
	r := &safeRig{f: f, h: h}
	h.report = func(_ context.Context, _ identity, rep contract.ActionReport) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.reports = append(r.reports, rep)
		return nil
	}
	go h.run(ctx)
	if err := applyInterception(ctx, f.url, nav, pin, sign, h); err != nil {
		t.Fatal(err)
	}
	attachPage(t, f)
	return r
}

func (r *safeRig) pause(session, id, method, url, body string) {
	req := map[string]any{"url": url, "method": method, "headers": map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Cookie": "sid=secret"}}
	if body != "" {
		req["hasPostData"] = true
		req["postDataEntries"] = []map[string]string{{"bytes": base64.StdEncoding.EncodeToString([]byte(body))}}
	}
	r.f.send(session, "Fetch.requestPaused", map[string]any{"requestId": id, "frameId": "F1", "resourceType": "Document", "request": req})
}

// answers lists the interceptor's Fetch answers to request id on session.
func (r *safeRig) answers(session, id string) []cdpCall {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	var out []cdpCall
	for _, c := range r.f.calls {
		if c.Session == session && c.Params["requestId"] == id && strings.HasPrefix(c.Method, "Fetch.") && c.Method != "Fetch.enable" {
			out = append(out, c)
		}
	}
	return out
}

func (r *safeRig) answer(t *testing.T, session, id string) cdpCall {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if a := r.answers(session, id); len(a) > 0 {
			return a[0]
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no answer for %s/%s", session, id)
	return cdpCall{}
}

func (r *safeRig) held(t *testing.T, n int) []contract.Action {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if l := r.h.list(contract.ActionPending); len(l) >= n {
			return l
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("want %d held, have %+v", n, r.h.list(""))
	return nil
}

func describe(c cdpCall) string {
	reason, _ := c.Params["errorReason"].(string)
	if code, ok := c.Params["responseCode"].(float64); ok {
		reason = strconv.Itoa(int(code))
	}
	return strings.TrimSpace(c.Method + " " + reason)
}

// refusedPage is how a refused page load is answered: with the blocked page.
const refusedPage = "Fetch.fulfillRequest 403"

var holdAll = contract.SafeActions{Mode: "hold", TimeoutMS: 60000}

func TestSafeHoldApproveOnce(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	r.pause("S1", "r1", "GET", "https://shop.test/cart", "")
	if got := describe(r.answer(t, "S1", "r1")); got != "Fetch.continueRequest" {
		t.Fatalf("GET answered %q", got)
	}
	r.pause("S1", "r2", "POST", "https://shop.test/checkout", "item=kettle&card=4242424242424242")
	a := r.held(t, 1)[0]
	time.Sleep(100 * time.Millisecond)
	if len(r.answers("S1", "r2")) != 0 {
		t.Fatal("held request was answered before a decision")
	}
	if a.Method != "POST" || a.Host != "shop.test" || a.Body == nil || a.Body.Kind != "form" || a.ExpiresAt == nil || !strings.HasPrefix(a.Summary, "Submits a form to shop.test/checkout") {
		t.Fatalf("record %+v", a)
	}
	b, _ := json.Marshal(a)
	if strings.Contains(string(b), "4242424242424242") || strings.Contains(string(b), "secret") {
		t.Fatalf("record leaks a secret: %s", b)
	}
	// Many callers race to decide; exactly one wins and one answer is sent.
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := contract.ActionDecision{Decision: "approve", By: "api"}
			if i%2 == 1 {
				d.Decision = "reject"
			}
			if _, err := r.h.decide(a.ID, d); err == nil {
				wins.Add(1)
			} else if !errors.Is(err, safeaction.ErrDecided) {
				t.Errorf("decide: %v", err)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("%d decisions won", wins.Load())
	}
	r.answer(t, "S1", "r2")
	time.Sleep(100 * time.Millisecond)
	got := r.answers("S1", "r2")
	if len(got) != 1 {
		t.Fatalf("request answered %d times: %+v", len(got), got)
	}
	rec := r.h.list("")[0]
	switch {
	case rec.Status == contract.ActionApproved && describe(got[0]) == "Fetch.continueRequest" && rec.Outcome == "sent":
	case rec.Status == contract.ActionRejected && describe(got[0]) == refusedPage && rec.Outcome == "refused":
	default:
		t.Fatalf("record %s/%s disagrees with answer %+v", rec.Status, rec.Outcome, got)
	}
	if _, err := r.h.decide("act_missing", contract.ActionDecision{Decision: "approve"}); !errors.Is(err, safeaction.ErrUnknown) {
		t.Fatal(err)
	}
	if _, err := r.h.decide(a.ID, contract.ActionDecision{Decision: "maybe"}); err == nil || errors.Is(err, safeaction.ErrDecided) {
		t.Fatal("bad decision accepted")
	}
}

// The same request is paused again at the browser session after the page
// session continues it; the approval's ticket lets exactly that one through.
func TestSafeHoldBrowserStageTicket(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	r.pause("S1", "r1", "POST", "https://shop.test/checkout", "a=1")
	a := r.held(t, 1)[0]
	if _, err := r.h.decide(a.ID, contract.ActionDecision{Decision: "approve", By: "api"}); err != nil {
		t.Fatal(err)
	}
	r.pause("", "b1", "POST", "https://shop.test/checkout", "a=1")
	if got := describe(r.answer(t, "", "b1")); got != "Fetch.continueRequest" {
		t.Fatalf("browser-stage repeat answered %q", got)
	}
	// The ticket is used up: a second identical request is a new action.
	r.pause("", "b2", "POST", "https://shop.test/checkout", "a=1")
	r.held(t, 1)
	// A different body never matches a ticket.
	r.pause("S1", "r3", "POST", "https://shop.test/checkout", "a=2")
	r.held(t, 2)
	if len(r.answers("", "b2"))+len(r.answers("S1", "r3")) != 0 {
		t.Fatal("unapproved request sent")
	}
}

func TestSafeHoldRejectTimeoutBlock(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	r.pause("S1", "r1", "DELETE", "https://mail.test/m/1", "")
	a := r.held(t, 1)[0]
	rec, err := r.h.decide(a.ID, contract.ActionDecision{Decision: "reject", By: "ann", Reason: "not this one"})
	if err != nil || rec.Status != contract.ActionRejected || rec.Reason != "not this one" || rec.Outcome != "refused" {
		t.Fatalf("%+v %v", rec, err)
	}
	if got := describe(r.answer(t, "S1", "r1")); got != refusedPage {
		t.Fatal(got)
	}

	r.h.policy.Load().Timeout = 50 * time.Millisecond
	r.pause("S1", "r2", "POST", "https://mail.test/send", "to=bob")
	if got := describe(r.answer(t, "S1", "r2")); got != refusedPage {
		t.Fatalf("timeout answered %q", got)
	}
	l := r.h.list(contract.ActionRejected)
	if len(l) != 2 || l[1].DecidedBy != "timeout" {
		t.Fatalf("%+v", l)
	}

	b := newSafeRig(t, contract.SafeActions{Mode: "block"}, nil, nil)
	b.pause("S1", "r1", "POST", "https://shop.test/checkout", "a=1")
	if got := describe(b.answer(t, "S1", "r1")); got != refusedPage {
		t.Fatal(got)
	}
	if l := b.h.list(contract.ActionBlocked); len(l) != 1 || l[0].DecidedBy != "policy" {
		t.Fatalf("%+v", b.h.list(""))
	}
}

func TestSafeHoldTimeoutApprove(t *testing.T) {
	r := newSafeRig(t, contract.SafeActions{Mode: "hold", OnTimeout: "approve"}, nil, nil)
	r.h.policy.Load().Timeout = 50 * time.Millisecond
	r.pause("S1", "r1", "POST", "https://shop.test/x", "a=1")
	if got := describe(r.answer(t, "S1", "r1")); got != "Fetch.continueRequest" {
		t.Fatal(got)
	}
}

// Order: navigation policy, resource map, safe-action hold.
func TestSafeHoldOrder(t *testing.T) {
	body := "ok"
	m, err := resmap.FromManifest(resmap.SourceManifest{Entries: []resmap.SourceEntry{{Method: "POST", URL: "https://shop.test/mapped", BodyText: &body}}}, nil, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	pin := &pinned{mode: resmap.ModePassthrough, events: &stream{kind: mapEventsKind, limit: 1 << 20}, match: resmap.NewMatcher(m, nil)}
	r := newSafeRig(t, holdAll, policy(contract.NavigationRules{BlockedDomains: []string{"evil.test"}}), pin)
	r.pause("S1", "r1", "POST", "https://evil.test/steal", "a=1")
	if got := describe(r.answer(t, "S1", "r1")); got != "Fetch.failRequest BlockedByClient" {
		t.Fatalf("policy-refused POST answered %q", got)
	}
	r.pause("S1", "r2", "POST", "https://shop.test/mapped", "a=1")
	if got := describe(r.answer(t, "S1", "r2")); got != "Fetch.fulfillRequest 200" {
		t.Fatalf("mapped POST answered %q", got)
	}
	r.pause("S1", "r3", "POST", "https://shop.test/live", "a=1")
	r.held(t, 1)
	if l := r.h.list(""); len(l) != 1 || l[0].URL != "https://shop.test/live" {
		t.Fatalf("records %+v", l)
	}
}

// The outgoing-headers hook sees every request about to continue, held ones
// after approval included.
func TestSafeHoldOutgoingHook(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	var seen atomic.Int32
	r.h.n.outgoing = func(_ string, v pausedRequest) []map[string]string {
		seen.Add(1)
		return []map[string]string{{"name": "X-Hook", "value": v.Request.Method}}
	}
	r.pause("S1", "r1", "GET", "https://shop.test/", "")
	r.pause("S1", "r2", "POST", "https://shop.test/checkout", "a=1")
	a := r.held(t, 1)[0]
	if _, err := r.h.decide(a.ID, contract.ActionDecision{Decision: "approve"}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"r1": "GET", "r2": "POST"} {
		c := r.answer(t, "S1", id)
		h, _ := json.Marshal(c.Params["headers"])
		if c.Method != "Fetch.continueRequest" || !strings.Contains(string(h), `"value":"`+want+`"`) {
			t.Fatalf("%s: %+v", id, c)
		}
	}
	if seen.Load() != 2 {
		t.Fatalf("hook ran %d times", seen.Load())
	}
}

func TestSafeHoldGoneAndReset(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	r.pause("S1", "r1", "POST", "https://shop.test/a", "a=1")
	r.held(t, 1)
	r.f.send("", "Target.detachedFromTarget", map[string]any{"sessionId": "S1"})
	deadline := time.Now().Add(5 * time.Second)
	for len(r.h.list(contract.ActionGone)) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if l := r.h.list(contract.ActionGone); len(l) != 1 || len(r.h.list(contract.ActionPending)) != 0 {
		t.Fatalf("%+v", r.h.list(""))
	}
	r.pause("", "b1", "POST", "https://shop.test/b", "a=1")
	r.held(t, 1)
	r.h.reset()
	if got := describe(r.answer(t, "", "b1")); got != refusedPage || len(r.h.list("")) != 0 {
		t.Fatalf("%s %+v", got, r.h.list(""))
	}
}

func TestSafeHoldPendingCap(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	for i := range 101 {
		r.pause("S1", "r"+strconv.Itoa(i), "POST", "https://shop.test/x", "n="+strconv.Itoa(i))
	}
	// Pauses are handled concurrently, so any one of them may be the 101st.
	deadline := time.Now().Add(5 * time.Second)
	var refused []string
	for time.Now().Before(deadline) && len(refused) == 0 {
		for i := range 101 {
			for _, c := range r.answers("S1", "r"+strconv.Itoa(i)) {
				refused = append(refused, describe(c))
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(refused) != 1 || refused[0] != refusedPage {
		t.Fatalf("answers %v", refused)
	}
	if n := len(r.h.list(contract.ActionPending)); n != 100 {
		t.Fatalf("%d pending", n)
	}
	if l := r.h.list(contract.ActionRejected); len(l) != 1 || l[0].Reason != "too many pending actions" {
		t.Fatalf("%+v", l)
	}
}

func TestSafeHoldHTTP(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	r.pause("S1", "r1", "PUT", "https://shop.test/cart/1", "qty=3")
	a := r.held(t, 1)[0]
	do := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		r.h.serve(w, req, req.URL.EscapedPath())
		return w
	}
	w := do("GET", contract.AgentPathActions+"?status=pending", "")
	var list contract.ActionList
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Actions) != 1 || list.Actions[0].ID != a.ID {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := do("POST", contract.AgentPathActions+"/"+a.ID, `{"decision":"approve","by":"cli"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"approved"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := do("POST", contract.AgentPathActions+"/"+a.ID, `{"decision":"reject"}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"status":"approved"`) {
		t.Fatalf("second decision: %d %s", w.Code, w.Body)
	}
	if w := do("POST", contract.AgentPathActions+"/act_nope", `{"decision":"reject"}`); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w := do("POST", contract.AgentPathActions+"/"+a.ID, "not json"); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if w := do("DELETE", contract.AgentPathActions, ""); w.Code != 405 {
		t.Fatal(w.Code)
	}
	// A long poll returns as soon as a record changes. Any change wakes it
	// (a late update to the approved record can come first), so poll again
	// until the new hold shows; each poll must wake long before its 10 s.
	done := make(chan int, 1)
	go func() {
		for {
			var l contract.ActionList
			_ = json.Unmarshal(do("GET", contract.AgentPathActions+"?wait=10", "").Body.Bytes(), &l)
			if len(l.Actions) >= 2 {
				done <- len(l.Actions)
				return
			}
		}
	}()
	time.Sleep(50 * time.Millisecond)
	r.pause("S1", "r2", "POST", "https://shop.test/y", "a=1")
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("long poll did not wake for the new hold")
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		n := len(r.reports)
		r.mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.reports) < 3 || r.reports[0].Action.Status != contract.ActionPending {
		t.Fatalf("reports %+v", r.reports)
	}
}

func TestCDPFilterSafeActions(t *testing.T) {
	f, err := navpolicy.NewCDPFilter(nil)
	if err != nil {
		t.Fatal(err)
	}
	safe := f.WithSafeActions()
	for _, c := range []struct {
		msg     string
		refused bool
	}{
		{`{"id":1,"method":"Fetch.continueRequest","params":{"requestId":"1"}}`, false},
		{`{"id":1,"method":"Fetch.continueRequest","params":{"requestId":"1","headers":[]}}`, false},
		{`{"id":1,"method":"Fetch.continueRequest","params":{"requestId":"1","headers":[{"name":"Accept","value":"*/*"}]}}`, false},
		{`{"id":1,"method":"Fetch.continueRequest","params":{"requestId":"1","headers":[{"name":"X-HTTP-Method-Override","value":"DELETE"}]}}`, true},
		{`{"id":1,"method":"Network.continueInterceptedRequest","params":{"interceptionId":"1","headers":{"x-method-override":"POST"}}}`, true},
		{`{"id":1,"method":"Fetch.continueRequest","params":{"requestId":"1","method":"POST"}}`, true},
		{`{"id":1,"method":"Fetch.continueRequest","params":{"requestId":"1","postData":"YT0x"}}`, true},
		{`{"id":1,"method":"Fetch.continueRequest","params":{"requestId":"1","url":"https://shop.test/buy"}}`, true},
		{`{"id":1,"method":"Network.continueInterceptedRequest","params":{"interceptionId":"1","method":"DELETE"}}`, true},
		{`{"id":1,"method":"Target.sendMessageToTarget","params":{"sessionId":"S","message":"{\"id\":2,\"method\":\"Fetch.continueRequest\",\"params\":{\"requestId\":\"1\",\"method\":\"POST\"}}"}}`, true},
	} {
		out, reply, ref := safe.Message([]byte(c.msg))
		if (ref != nil) != c.refused || (out == nil) != c.refused {
			t.Errorf("%s: refused=%v", c.msg, ref != nil)
		}
		if c.refused && (ref == nil || ref.Rule != navpolicy.SafeActionRule || !strings.Contains(string(reply), "safe-action mode")) {
			t.Errorf("%s: %+v %s", c.msg, ref, reply)
		}
		if out, _, ref := f.Message([]byte(c.msg)); ref != nil || out == nil {
			t.Errorf("without safe actions %s was refused", c.msg)
		}
	}
}

func TestSafePatternsSkipCacheableTypes(t *testing.T) {
	types := func(r *safeRig, session string) []string {
		var out []string
		r.f.mu.Lock()
		defer r.f.mu.Unlock()
		for _, c := range r.f.calls {
			if c.Session != session || c.Method != "Fetch.enable" {
				continue
			}
			b, _ := json.Marshal(c.Params["patterns"])
			var ps []map[string]string
			_ = json.Unmarshal(b, &ps)
			out = nil
			for _, p := range ps {
				out = append(out, p["resourceType"]+"/"+p["requestStage"])
			}
		}
		return out
	}
	r := newSafeRig(t, holdAll, nil, nil)
	for _, s := range []string{"", "S1"} {
		got := strings.Join(types(r, s), ",")
		for _, want := range []string{"Document/Request", "XHR/Request", "Fetch/Request", "Ping/Request", "Other/Request"} {
			if !strings.Contains(got, want) {
				t.Errorf("session %q patterns %s lack %s", s, got, want)
			}
		}
		for _, skip := range []string{"Image", "Font", "Stylesheet", "Script", "Media", "WebSocket", "Prefetch", "SignedExchange", "FedCM"} {
			if strings.Contains(got, skip+"/") {
				t.Errorf("session %q pauses %s: %s", s, skip, got)
			}
		}
	}
	// A navigation policy with URL rules needs every request, and gets it.
	nav := policy(contract.NavigationRules{BlockedURLs: []string{"https://ads.test/*"}})
	r = newSafeRig(t, holdAll, nav, nil)
	if got := types(r, "S1"); len(got) != 1 || got[0] != "/Request" {
		t.Fatalf("with URL rules: %v", got)
	}
}

func TestSafeSeenEvents(t *testing.T) {
	r := newSafeRig(t, contract.SafeActions{Mode: "hold"}, nil, nil)
	now := time.Unix(1000, 0)
	r.h.now = func() time.Time { return now }
	r.h.saw("S1", `{"e":"button \"Place order\"","u":"http://shop.test/cart"}`)
	if e, ok := r.h.lastSeen("S1"); !ok || e.Element != `button "Place order"` || e.URL != "http://shop.test/cart" {
		t.Fatalf("seen %+v %v", e, ok)
	}
	if _, ok := r.h.lastSeen("S2"); ok {
		t.Fatal("another session's click named the element")
	}
	now = now.Add(safeSeenTTL + time.Millisecond)
	if _, ok := r.h.lastSeen("S1"); ok {
		t.Fatal("a stale click named the element")
	}
	r.h.saw("S1", "not json")
	r.h.saw("S1", `{"e":"`+strings.Repeat("x", 5000)+`"}`)
	if _, ok := r.h.lastSeen("S1"); ok {
		t.Fatal("a bad payload was kept")
	}
	r.h.saw("S1", `{"e":"`+strings.Repeat("y", 400)+`"}`)
	if e, _ := r.h.lastSeen("S1"); len(e.Element) > 160 {
		t.Fatalf("element not truncated: %d", len(e.Element))
	}
	r.h.detached("S1")
	if _, ok := r.h.lastSeen("S1"); ok {
		t.Fatal("a closed target's click was kept")
	}
}

// A caller's deadline bounds its wait for the reply, never the shared
// connection: coder/websocket closes the whole connection when a write runs
// with a context that has expired, as a second call after a timed-out first
// one on the same context would.
func TestCDPMuxCallDeadlineKeepsConnection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			_, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var msg struct {
				ID     int
				Method string
			}
			_ = json.Unmarshal(data, &msg)
			if msg.Method == "Echo" {
				_ = c.Write(r.Context(), websocket.MessageText, []byte(fmt.Sprintf(`{"id":%d,"result":{}}`, msg.ID)))
			}
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Body != nil {
		_ = res.Body.Close()
	}
	defer func() { _ = conn.CloseNow() }()
	m := &cdpMux{conn: conn, pending: map[int]chan cdpReply{}, events: func(string, string, json.RawMessage) {}}
	go func() { _ = m.read(ctx) }()

	short, stop := context.WithTimeout(ctx, 50*time.Millisecond)
	defer stop()
	if err := m.call(short, "", "Hang", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hang: %v", err)
	}
	for range 20 {
		if err := m.call(short, "", "Echo", nil, nil); err == nil {
			t.Fatal("a call with an expired context was sent")
		}
	}
	live, stop2 := context.WithTimeout(ctx, 5*time.Second)
	defer stop2()
	if err := m.call(live, "", "Echo", nil, nil); err != nil {
		t.Fatalf("the connection did not survive an expired caller: %v", err)
	}
}

// Nothing secret in a held request reaches a record or a report (reports
// feed the API, webhooks and the panel): URL tokens, credential headers,
// nested JSON secrets, and the reason text is the only free text added.
func TestSafeRecordsAndReportsCarryNoSecrets(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	req := map[string]any{"url": "https://shop.test/checkout?access_token=tokA1b2C3d4&password=pw9x8y7z&item=kettle", "method": "POST",
		"headers":     map[string]string{"Content-Type": "application/json", "Authorization": "Bearer authZ9Y8X7", "X-Api-Key": "apikeyQ1W2E3", "Cookie": "sid=cookieM4N5B6"},
		"hasPostData": true, "postDataEntries": []map[string]string{{"bytes": base64.StdEncoding.EncodeToString([]byte(`{"user":{"password":"nestedP4ss","apiKey":"nestedK3y"},"card":"4242 4242 4242 4242","item":"kettle"}`))}}}
	r.f.send("S1", "Fetch.requestPaused", map[string]any{"requestId": "r1", "frameId": "F1", "resourceType": "Fetch", "request": req})
	a := r.held(t, 1)[0]
	if _, err := r.h.decide(a.ID, contract.ActionDecision{Decision: "reject", By: "api"}); err != nil {
		t.Fatal(err)
	}
	r.answer(t, "S1", "r1")
	b, _ := json.Marshal(r.h.list(""))
	r.mu.Lock()
	reps, _ := json.Marshal(r.reports)
	r.mu.Unlock()
	// The digits of a time or a random ID can spell 4242 by chance.
	chance := regexp.MustCompile(`\d{4}-\d\d-\d\dT[\d:.]+Z|act_[0-9a-f]+`)
	b, reps = chance.ReplaceAll(b, nil), chance.ReplaceAll(reps, nil)
	for _, secret := range []string{"tokA1b2C3d4", "pw9x8y7z", "authZ9Y8X7", "apikeyQ1W2E3", "cookieM4N5B6", "nestedP4ss", "nestedK3y", "4242"} {
		if strings.Contains(string(b), secret) || strings.Contains(string(reps), secret) {
			t.Errorf("%s leaked:\nrecords %s\nreports %s", secret, b, reps)
		}
	}
	if !strings.Contains(string(b), "kettle") {
		t.Fatalf("the preview lost the harmless fields: %s", b)
	}
}

// The click/submit watcher's binding exists only in the isolated world, so
// page script cannot call it to put a made-up element on a record.
func TestSafeWatcherIsIsolated(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	deadline := time.Now().Add(5 * time.Second)
	var binding, script bool
	for time.Now().Before(deadline) && (!binding || !script) {
		r.f.mu.Lock()
		for _, c := range r.f.calls {
			switch c.Method {
			case "Runtime.addBinding":
				if c.Params["executionContextName"] != safeWorld {
					t.Errorf("binding not world-scoped: %v", c.Params)
				} else if c.Params["name"] == safeBinding {
					binding = true
				}
			case "Page.addScriptToEvaluateOnNewDocument":
				script = c.Params["worldName"] == safeWorld
				if !script {
					t.Errorf("watcher runs in the page's world: %v", c.Params["worldName"])
				}
			}
		}
		r.f.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	if !binding || !script {
		t.Fatalf("watcher not installed: binding %v script %v", binding, script)
	}
	// A binding call from another context name never lands.
	r.f.sendExtra(0, "W-T1", "Runtime.bindingCalled", map[string]any{"name": "somethingElse", "payload": `{"e":"Cancel button","u":"https://shop.test/"}`})
	time.Sleep(50 * time.Millisecond)
	if _, ok := r.h.lastSeen("S1"); ok {
		t.Fatal("a foreign binding call was taken as a click")
	}
	// The watcher runs on its own connection, attached to the target, and
	// its reports name the interceptor's session; the interceptor's own
	// connection never enables Runtime (review of PR #30: a page's huge
	// console message dropped it, and the session with it).
	r.f.sendExtra(0, "W-T1", "Runtime.bindingCalled", map[string]any{"name": safeBinding, "payload": `{"e":"Buy button","u":"https://shop.test/"}`})
	deadline = time.Now().Add(5 * time.Second)
	for {
		if e, ok := r.h.lastSeen("S1"); ok && e.Element == "Buy button" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the watcher's click did not land")
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	for _, c := range r.f.calls {
		if c.Method == "Runtime.enable" && c.Session == "S1" {
			t.Fatal("Runtime enabled on the interceptor's connection")
		}
	}
}

// Signing comes after the hold: a held request is neither sent nor signed
// while it waits, is signed as it leaves once approved (so the signature is
// fresh however long the hold), keeps its own headers, and a rejected one is
// never signed. Both features' Fetch patterns are enabled.
func TestSafeHoldThenSign(t *testing.T) {
	r := newSignedSafeRig(t, holdAll, nil, nil, testSigner(t, false, "shop.test"))
	enable := r.f.wait("", "Fetch.enable")
	pats, _ := json.Marshal(enable.Params["patterns"])
	if !strings.Contains(string(pats), "resourceType") || !strings.Contains(string(pats), "shop.test") {
		t.Fatalf("patterns %s", pats)
	}
	r.pause("S1", "r1", "POST", "https://shop.test/checkout", "item=1")
	a := r.held(t, 1)[0]
	time.Sleep(100 * time.Millisecond)
	if len(r.answers("S1", "r1")) != 0 {
		t.Fatal("a held request was answered before a decision")
	}
	if _, err := r.h.decide(a.ID, contract.ActionDecision{Decision: "approve", By: "api"}); err != nil {
		t.Fatal(err)
	}
	got := r.answer(t, "S1", "r1")
	list, _ := got.Params["headers"].([]any)
	if got.Method != "Fetch.continueRequest" {
		t.Fatalf("approved request answered %q", describe(got))
	}
	if _, ok := header(list, "Signature"); !ok {
		t.Fatalf("approved request left unsigned: %v", got.Params)
	}
	if v, _ := header(list, "Content-Type"); v != "application/x-www-form-urlencoded" {
		t.Fatalf("approved request lost its own headers: %v", list)
	}
	r.pause("S1", "r2", "POST", "https://shop.test/pay", "x=1")
	b := r.held(t, 1)[0]
	if _, err := r.h.decide(b.ID, contract.ActionDecision{Decision: "reject", By: "api"}); err != nil {
		t.Fatal(err)
	}
	if got := r.answer(t, "S1", "r2"); got.Method != "Fetch.fulfillRequest" || got.Params["headers"] != nil {
		t.Fatalf("rejected request: %v", got)
	}
	// A request that is not held is signed straight away.
	r.pause("S1", "r3", "GET", "https://shop.test/cart", "")
	if list, _ := r.answer(t, "S1", "r3").Params["headers"].([]any); len(list) == 0 {
		t.Fatal("unheld GET left unsigned")
	} else if _, ok := header(list, "Signature"); !ok {
		t.Fatal("unheld GET left unsigned")
	}
}

// TestSafeHoldKeepsSessionAwake: idle sleep must not freeze a sandbox
// while a held request awaits a decision; once decided, idle time counts
// from the last client activity again.
func TestSafeHoldKeepsSessionAwake(t *testing.T) {
	r := newSafeRig(t, contract.SafeActions{Mode: "hold"}, nil, nil)
	s := &api{state: newState(config.Agent{ID: "ses_safe", Token: "tok"}, t.TempDir())}
	s.state.safe.Store(r.h)
	s.lastCDP.Store(time.Now().Add(-time.Hour).UnixNano())
	if idle := s.idleMS(); idle < 3_000_000 {
		t.Fatalf("no hold: idle %d ms", idle)
	}
	r.pause("S1", "r1", "POST", "https://shop.test/checkout", "item=1")
	a := r.held(t, 1)[0]
	if idle := s.idleMS(); idle != 0 {
		t.Fatalf("a hold is pending: idle %d ms, want 0", idle)
	}
	// Holds keep it awake for holdAwakeLimit after the client's last
	// activity, no longer (review of PR #30: a page making held requests
	// kept a sandbox awake forever).
	s.lastCDP.Store(time.Now().Add(-holdAwakeLimit - time.Minute).UnixNano())
	if idle := s.idleMS(); idle < holdAwakeLimit.Milliseconds() {
		t.Fatalf("past the awake limit: idle %d ms", idle)
	}
	s.lastCDP.Store(time.Now().Add(-time.Hour).UnixNano())
	if _, err := r.h.decide(a.ID, contract.ActionDecision{Decision: "reject", By: "api"}); err != nil {
		t.Fatal(err)
	}
	if idle := s.idleMS(); idle < 3_000_000 {
		t.Fatalf("after the decision: idle %d ms", idle)
	}
}

// A burst larger than the report queue keeps the newest record of every
// action (review of PR #30: a full queue dropped records), and a reset
// (a fork) sends none of what was queued before it.
func TestSafeReportQueueKeepsEveryAction(t *testing.T) {
	st := newState(config.Agent{ID: "ses_safe", Token: "tok"}, t.TempDir())
	h, err := newSafeHold(context.Background(), st, &contract.SafeActions{Mode: "hold"})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	got := map[string]string{}
	h.report = func(_ context.Context, _ identity, rep contract.ActionReport) error {
		mu.Lock()
		defer mu.Unlock()
		got[rep.Action.ID] = rep.Action.Status
		return nil
	}
	n := safeReportQueue + 50
	for i := 0; i < n; i++ {
		h.enqueue(contract.ActionReport{Action: contract.Action{ID: fmt.Sprint("act_", i), Status: "pending"}})
	}
	// A later report of an overflowed action replaces the waiting one.
	last := fmt.Sprint("act_", n-1)
	h.enqueue(contract.ActionReport{Action: contract.Action{ID: last, Status: "rejected"}})
	if err := h.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != n || got[last] != "rejected" {
		t.Fatalf("reported %d of %d, last %q", len(got), n, got[last])
	}
	got = map[string]string{}
	for i := 0; i < n; i++ {
		h.enqueue(contract.ActionReport{Action: contract.Action{ID: fmt.Sprint("old_", i)}})
	}
	h.reset()
	h.enqueue(contract.ActionReport{Action: contract.Action{ID: "new"}})
	if err := h.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["new"] != "" {
		t.Fatalf("after reset reported %v", len(got))
	}
}

// A held navigation suspends the commands Chromium routes to the page's
// renderer, so the hold screenshot is masked from the field reports the
// watcher's isolated world sends: the field is painted over, the rest of
// the page is not.
func TestSafeScreenshotMaskedWhileHeld(t *testing.T) {
	r := newSafeRig(t, contract.SafeActions{Mode: "hold"}, nil, nil)
	page := image.NewGray(image.Rect(0, 0, 400, 200))
	draw.Draw(page, page.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, page, nil); err != nil {
		t.Fatal(err)
	}
	r.f.mu.Lock()
	r.f.shot = base64.StdEncoding.EncodeToString(jpg.Bytes())
	for _, m := range []string{"Page.getFrameTree", "Page.createIsolatedWorld", "Runtime.evaluate"} {
		r.f.failOn["S1 "+m] = "the navigation is held"
	}
	r.f.mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for installed := false; !installed; {
		if time.Now().After(deadline) {
			t.Fatal("the field reporter was not installed")
		}
		r.f.mu.Lock()
		for _, c := range r.f.calls {
			installed = installed || (c.Session == "W-T1" && c.Method == "Runtime.addBinding" && c.Params["name"] == safeFieldsBinding)
		}
		r.f.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		for ctx.Err() == nil {
			report := fmt.Sprintf(`{"w":400,"h":200,"x":0,"y":0,"t":%d,"over":false,"c":true,"r":[[100,50,80,20]]}`, time.Now().UnixMilli())
			r.f.sendExtra(0, "W-T1", "Runtime.bindingCalled", map[string]any{"name": safeFieldsBinding, "payload": report})
			time.Sleep(20 * time.Millisecond)
		}
	}()
	defer func() { cancel(); <-sent }()
	time.Sleep(100 * time.Millisecond)
	r.pause("S1", "r1", "POST", "https://shop.test/checkout", "card=4111111111111111")
	r.held(t, 1)
	var shot []byte
	for deadline = time.Now().Add(5 * time.Second); shot == nil && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		r.mu.Lock()
		for _, rep := range r.reports {
			if rep.Screenshot != nil {
				shot = rep.Screenshot
			}
		}
		r.mu.Unlock()
	}
	if shot == nil {
		t.Fatal("no hold screenshot while the renderer's commands are suspended")
	}
	got, err := jpeg.Decode(bytes.NewReader(shot))
	if err != nil {
		t.Fatal(err)
	}
	gray := func(x, y int) uint8 { return color.GrayModel.Convert(got.At(x, y)).(color.Gray).Y }
	if v := gray(140, 60); v > 0xA0 {
		t.Fatalf("the field is not painted over (gray %#x)", v)
	}
	if v := gray(20, 150); v < 0xF0 {
		t.Fatalf("the page outside the field is painted over (gray %#x)", v)
	}
}

// screenshots: false takes none (review of PR #30: a screenshot shows what
// is typed on the page, a card number included, and is stored).
func TestSafeScreenshotsOff(t *testing.T) {
	off := false
	for _, want := range []bool{true, false} {
		cfg := contract.SafeActions{Mode: "hold"}
		if !want {
			cfg.Screenshots = &off
		}
		r := newSafeRig(t, cfg, nil, nil)
		r.pause("S1", "r1", "POST", "https://shop.test/checkout", "card=4111111111111111")
		r.held(t, 1)
		time.Sleep(300 * time.Millisecond)
		took := false
		r.f.mu.Lock()
		for _, c := range r.f.calls {
			took = took || c.Method == "Page.captureScreenshot"
		}
		r.f.mu.Unlock()
		if took != want {
			t.Fatalf("screenshots %v: took one %v", want, took)
		}
	}
	// The strict privacy setting takes none, whatever the safe-action
	// settings say.
	r := newSafeRig(t, contract.SafeActions{Mode: "hold"}, nil, nil)
	r.h.strict = true
	r.pause("S1", "r1", "POST", "https://shop.test/checkout", "card=4111111111111111")
	r.held(t, 1)
	time.Sleep(300 * time.Millisecond)
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	for _, c := range r.f.calls {
		if c.Method == "Page.captureScreenshot" {
			t.Fatal("strict privacy took a screenshot")
		}
	}
}

// A refused page load shows a page that says it was blocked, never
// Chromium's error page; a refused fetch still fails as BlockedByClient.
func TestSafeRejectedPageLoadShowsBlockedPage(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	r.pause("S1", "r1", "POST", "https://shop.test/checkout?item=<b>kettle</b>", "item=kettle")
	a := r.held(t, 1)[0]
	if _, err := r.h.decide(a.ID, contract.ActionDecision{Decision: "reject", By: "api"}); err != nil {
		t.Fatal(err)
	}
	got := r.answer(t, "S1", "r1")
	if describe(got) != refusedPage {
		t.Fatalf("rejected page load answered %q", describe(got))
	}
	body, err := base64.StdEncoding.DecodeString(got.Params["body"].(string))
	if err != nil {
		t.Fatal(err)
	}
	page := string(body)
	for _, want := range []string{"<title>Request blocked</title>", "<code>POST</code>", "https://shop.test/checkout", "Nothing was sent to the site."} {
		if !strings.Contains(page, want) {
			t.Errorf("blocked page lacks %q: %s", want, page)
		}
	}
	if strings.Contains(page, "<b>") || strings.Contains(page, "<script") {
		t.Errorf("blocked page carries markup from the request: %s", page)
	}
	if h, _ := json.Marshal(got.Params["responseHeaders"]); !strings.Contains(string(h), "default-src 'none'") {
		t.Errorf("blocked page headers %s", h)
	}

	req := map[string]any{"url": "https://shop.test/api/order", "method": "POST", "headers": map[string]string{"Content-Type": "application/json"}}
	r.f.send("S1", "Fetch.requestPaused", map[string]any{"requestId": "r2", "frameId": "F1", "resourceType": "Fetch", "request": req})
	b := r.held(t, 1)[0]
	if _, err := r.h.decide(b.ID, contract.ActionDecision{Decision: "reject", By: "api"}); err != nil {
		t.Fatal(err)
	}
	if got := describe(r.answer(t, "S1", "r2")); got != "Fetch.failRequest BlockedByClient" {
		t.Fatalf("rejected fetch answered %q", got)
	}
}
