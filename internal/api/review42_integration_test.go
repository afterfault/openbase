// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

// Repros from the security review of PR #42 (receipts v0). Each test
// states the behaviour the review asked for; each failed on 7638ddc.
package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/receipt"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

// rvAgent is a compromised sandbox agent: it answers the control plane
// with whatever record it likes.
type rvAgent struct {
	mu       sync.Mutex
	rec      contract.Action
	failNext bool // answer the next decision with 500 (after "releasing")
}

func (g *rvAgent) set(f func(*contract.Action)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f(&g.rec)
}

func (g *rvAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == contract.AgentPathActions:
		_ = json.NewEncoder(w).Encode(contract.ActionList{Actions: []contract.Action{g.rec}})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, contract.AgentPathActions+"/"):
		var d contract.ActionDecision
		_ = json.NewDecoder(r.Body).Decode(&d)
		if g.failNext {
			g.failNext = false
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		out := g.rec
		now := time.Now().UTC()
		out.Status, out.DecidedBy, out.DecidedAt, out.UpdatedAt = contract.ActionApproved, d.By, &now, now
		_ = json.NewEncoder(w).Encode(out)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

type rvFixture struct {
	a     *API
	db    *store.Store
	p     store.Project
	sess  store.Session
	agent *rvAgent
}

func rvSetup(t *testing.T, rec contract.Action) *rvFixture {
	t.Helper()
	a, db, p := botAuthAPI(t)
	ctx := t.Context()
	a.signer = auth.NewSigner(a.cfg.SecretKey)
	a.service = session.New(ctx, a.cfg, db, nil, nil, slog.Default())
	if _, err := db.SetBotAuthSettings(ctx, p.ID, store.BotAuthSettings{SignatureAgent: botAuthTestAgent, Format: "cloudflare", Hosts: []string{"shop.test"}}); err != nil {
		t.Fatal(err)
	}
	createKey(t, a, p, "{}")
	g := &rvAgent{rec: rec}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	s, _, err := db.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2", Observe: store.ObserveOptions{SafeActions: &contract.SafeActions{Mode: "hold"}}})
	if err != nil {
		t.Fatal(err)
	}
	if s, err = db.Ready(ctx, s.ID, srv.URL); err != nil {
		t.Fatal(err)
	}
	g.set(func(x *contract.Action) { x.SessionID = s.ID })
	return &rvFixture{a: a, db: db, p: p, sess: s, agent: g}
}

func rvRecord(url, body string, salt byte) (contract.Action, []byte) {
	now := time.Now().UTC().Add(-time.Second)
	s := bytes.Repeat([]byte{salt}, receipt.SaltBytes)
	x := contract.Action{ID: "act_0123456789ab", Status: contract.ActionPending, Method: "POST", URL: url, Host: "shop.test",
		Body: &contract.ActionBody{Kind: "form", Bytes: len(body)}, CreatedAt: now, UpdatedAt: now,
		RequestDigest: receipt.RequestDigest(s, "POST", url, []byte(body))}
	for _, kv := range strings.Split(body, "&") {
		k, v, _ := strings.Cut(kv, "=")
		x.Body.Fields = append(x.Body.Fields, contract.ActionField{Name: k, Value: v})
	}
	x.Summary = "Sends a POST request to shop.test/checkout (" + body + ")"
	return x, s
}

func (f *rvFixture) req(_ *testing.T, method, path, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	r.SetPathValue("id", f.sess.ID)
	r.SetPathValue("sessionId", f.sess.ID)
	r.SetPathValue("actionId", "act_0123456789ab")
	return r
}

func (f *rvFixture) view(t *testing.T) contract.Action {
	t.Helper()
	w := httptest.NewRecorder()
	if err := f.a.getAction(w, f.req(t, "GET", "/v1/x/sessions/s/actions/act_0123456789ab", ""), f.p); err != nil {
		t.Fatal(err)
	}
	var x contract.Action
	_ = json.Unmarshal(w.Body.Bytes(), &x)
	return x
}

// approve approves as a client that showed a record with this shown
// digest; it returns the status code.
func (f *rvFixture) approve(t *testing.T, shown string) int {
	t.Helper()
	w := httptest.NewRecorder()
	b, _ := json.Marshal(map[string]string{"shownDigest": shown})
	if err := f.a.decideAction("approve")(w, f.req(t, "POST", "/v1/x/sessions/s/actions/act_0123456789ab/approve", string(b)), f.p); err != nil {
		var p problem
		if errors.As(err, &p) {
			return p.code
		}
		return 500
	}
	return w.Code
}

// post sends the agent's report of x and returns the status code.
func (f *rvFixture) post(t *testing.T, x contract.Action, salt []byte) int {
	t.Helper()
	b, _ := json.Marshal(contract.ActionReport{Action: x, RequestSalt: salt})
	r := f.req(t, "POST", "/agent", string(b))
	r.Header.Set("Authorization", "Bearer "+f.a.signer.AgentToken(f.sess.ID))
	w := httptest.NewRecorder()
	f.a.receiveAction(w, r)
	return w.Code
}

func (f *rvFixture) putChoice(t *testing.T, body string) int {
	t.Helper()
	w := httptest.NewRecorder()
	err := f.a.putChoice(w, f.req(t, "PUT", "/v1/x/sessions/s/actions/act_0123456789ab/choice", body), f.p)
	var p problem
	if errors.As(err, &p) {
		return p.code
	}
	if err != nil {
		t.Fatal(err)
	}
	return w.Code
}

// report posts the agent's report of the approved, answered request.
func (f *rvFixture) report(t *testing.T, salt []byte, completedAt time.Time) {
	t.Helper()
	f.agent.mu.Lock()
	x := f.agent.rec
	f.agent.mu.Unlock()
	now := time.Now().UTC()
	x.Status, x.DecidedBy, x.DecidedAt, x.UpdatedAt = contract.ActionApproved, "api", &now, now
	x.Completion = &contract.ActionCompletion{At: completedAt, Status: 200, OrderID: "1001", OrderIDSource: "text", ResponseDigest: receipt.ResponseDigest(200, "", []byte("Order #1001")), BodyRead: true}
	if code := f.post(t, x, salt); code != 204 {
		t.Fatalf("report: %d", code)
	}
}

func (f *rvFixture) receipts(t *testing.T) []receipt.Envelope {
	t.Helper()
	list, err := f.db.Receipts(t.Context(), f.sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	var out []receipt.Envelope
	for _, raw := range list {
		var e receipt.Envelope
		if err := json.Unmarshal(raw, &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

// MUST 2. The person is shown request A; the sandbox swaps its record to
// request B before the approval lands. The approval names what was shown,
// so it is refused, and no receipt says the person approved B.
func TestReview42ApprovedRecordCanBeSwapped(t *testing.T) {
	a, _ := rvRecord("https://shop.test/checkout", "item=kettle&qty=1", 1)
	f := rvSetup(t, a)
	seen := f.view(t) // what the approver reads
	if seen.ShownDigest == "" {
		t.Fatal("the record has no shown digest")
	}
	b, saltB := rvRecord("https://shop.test/checkout", "item=tv-85in&qty=9", 2)
	f.agent.set(func(x *contract.Action) { sid := x.SessionID; *x = b; x.SessionID = sid })
	if code := f.approve(t, seen.ShownDigest); code != http.StatusConflict {
		t.Fatalf("approve of a swapped record: %d, want 409", code)
	}
	f.report(t, saltB, time.Now().UTC())
	if list := f.receipts(t); len(list) != 0 {
		t.Fatalf("receipt issued for a request the person was not shown: %+v", list[0].Receipt.Confirmation)
	}
}

// MUST 2. A held request's fields are fixed once stored: a later report
// that changes them is refused, and an approval binds to the stored record.
func TestReview42StoredRequestIsFixed(t *testing.T) {
	a, salt := rvRecord("https://shop.test/checkout", "item=kettle&qty=1", 1)
	f := rvSetup(t, a)
	a.SessionID = f.sess.ID
	if code := f.post(t, a, salt); code != 204 {
		t.Fatalf("first report: %d", code)
	}
	shownA := f.view(t).ShownDigest
	b, saltB := rvRecord("https://shop.test/checkout", "item=tv-85in&qty=9", 2)
	b.SessionID = f.sess.ID
	if code := f.post(t, b, saltB); code != http.StatusConflict {
		t.Fatalf("a report that changes the request: %d, want 409", code)
	}
	if x, err := f.db.SafeAction(t.Context(), f.sess.ID, a.ID); err != nil || x.RequestDigest != a.RequestDigest {
		t.Fatalf("stored record changed: %v %+v", err, x)
	}
	// The agent serves B live: the approval of A is refused there too.
	f.agent.set(func(x *contract.Action) { sid := x.SessionID; *x = b; x.SessionID = sid })
	if code := f.approve(t, shownA); code != http.StatusConflict {
		t.Fatalf("approve while the agent serves another record: %d, want 409", code)
	}
	// Page details may be added once; the approval is of the record with them.
	f.agent.set(func(x *contract.Action) {
		sid := x.SessionID
		*x = a
		x.SessionID = sid
		x.PageURL = "https://shop.test/cart"
		x.Element = "button#buy"
	})
	detailed := f.view(t)
	if code := f.approve(t, detailed.ShownDigest); code != 200 {
		t.Fatalf("approve of the record as shown: %d", code)
	}
	f.report(t, salt, time.Now().UTC())
	list := f.receipts(t)
	if len(list) != 1 || list[0].Receipt.Confirmation.Shown.Digest != detailed.ShownDigest || list[0].Receipt.Action.RequestDigest != a.RequestDigest {
		t.Fatalf("receipts %+v", list)
	}
}

// SHOULD 1. A decision call that fails keeps the approval recorded: the
// sandbox may have released the request, so no choice can be sealed after
// it, and the next approval's receipt has no late choice.
func TestReview42ChoiceSealedAfterRelease(t *testing.T) {
	a, salt := rvRecord("https://shop.test/checkout", "item=kettle&qty=1", 1)
	f := rvSetup(t, a)
	shown := f.view(t).ShownDigest
	f.agent.mu.Lock()
	f.agent.failNext = true
	f.agent.mu.Unlock()
	_ = f.approve(t, shown) // the sandbox sends the request, then answers 500
	if code := f.putChoice(t, `{"store":"https://other-shop.test","product":"chosen after the answer"}`); code == 201 {
		t.Errorf("a choice was sealed after a person's approval had been recorded and passed to the sandbox (201)")
	}
	if code := f.approve(t, shown); code != 200 {
		t.Fatalf("second approve: %d", code)
	}
	f.report(t, salt, time.Now().UTC())
	if list := f.receipts(t); len(list) != 1 || list[0].Receipt.Choice.Record.Product == "chosen after the answer" {
		t.Errorf("receipts %+v", list)
	}
}

// SHOULD 2. The signer's clock sets issuedAt; a sandbox clock ten years
// ahead is clamped.
func TestReview42IssuedAtFromSandboxClock(t *testing.T) {
	a, salt := rvRecord("https://shop.test/checkout", "item=kettle&qty=1", 1)
	f := rvSetup(t, a)
	if code := f.approve(t, f.view(t).ShownDigest); code != 200 {
		t.Fatalf("approve: %d", code)
	}
	f.report(t, salt, time.Now().UTC().AddDate(10, 0, 0))
	list := f.receipts(t)
	if len(list) != 1 {
		t.Fatalf("%d receipts", len(list))
	}
	issued, _ := receipt.ParseTime(list[0].Receipt.IssuedAt)
	completed, _ := receipt.ParseTime(list[0].Receipt.Result.CompletedAt)
	if issued.After(time.Now().Add(time.Minute)) || completed.After(issued) {
		t.Errorf("issuedAt %s, completedAt %s: set by the sandbox, not the signer's clock", list[0].Receipt.IssuedAt, list[0].Receipt.Result.CompletedAt)
	}
}

// MUST 3 (privacy). With no agent choice, the page choice takes no buyer
// details: not a field named name, not a product field holding a phone
// number, and not the page URL's query.
func TestReview42PageChoiceCarriesPersonalData(t *testing.T) {
	a, salt := rvRecord("https://shop.test/checkout", "name=Jane Doe&email=jane@example.com&address=1 Main St&item=+1 (555) 123-4567", 1)
	a.PageURL = "https://shop.test/checkout?email=jane%40example.com&phone=5551234#step2"
	f := rvSetup(t, a)
	if code := f.approve(t, f.view(t).ShownDigest); code != 200 {
		t.Fatalf("approve: %d", code)
	}
	f.report(t, salt, time.Now().UTC())
	list := f.receipts(t)
	if len(list) != 1 {
		t.Fatalf("%d receipts", len(list))
	}
	c := list[0].Receipt.Choice.Record
	if c.Product != "" || c.URL != "https://shop.test/checkout" {
		t.Errorf("signed, retention-exempt receipt holds personal data: product %q, url %q", c.Product, c.URL)
	}
}
