// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/safeaction"
)

// These tests come from counterexamples TLC found in spec/tla/SafeAction.tla
// (docs/safe-actions.md, "What is formally checked").

func (r *safeRig) seal(body string) int {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/x/seal", strings.NewReader(body))
	r.h.serve(w, req, req.URL.EscapedPath())
	return w.Code
}

// BugEndTimer and BugForkTimer: a held request's timer could approve it
// after the session ended, or in a checkpoint's fork, which copies the
// agent with its timers. A seal rejects what is held and refuses new holds
// until it is lifted or the fork rebinds.
func TestSafeSealRejectsAndRefuses(t *testing.T) {
	r := newSafeRig(t, contract.SafeActions{Mode: "hold", TimeoutMS: 60000, OnTimeout: "approve"}, nil, nil)
	r.pause("S1", "r1", "POST", "https://shop.test/a", "a=1")
	r.held(t, 1)
	if c := r.seal(`{"sealed":true,"by":"session_end"}`); c != http.StatusOK {
		t.Fatalf("seal: HTTP %d", c)
	}
	if got := describe(r.answer(t, "S1", "r1")); got != refusedPage {
		t.Fatalf("held request answered %q", got)
	}
	if l := r.h.list(contract.ActionRejected); len(l) != 1 || l[0].DecidedBy != "session_end" || l[0].Outcome != "refused" {
		t.Fatalf("after the seal %+v", r.h.list(""))
	}
	r.pause("S1", "r2", "POST", "https://shop.test/b", "a=2")
	if got := describe(r.answer(t, "S1", "r2")); got != refusedPage || len(r.h.list(contract.ActionPending)) != 0 {
		t.Fatalf("a hold while sealed: %q %+v", got, r.h.list(""))
	}
	// Only a fork's rebind lifts a session end's seal.
	if c := r.seal(`{"sealed":false}`); c != http.StatusConflict {
		t.Fatalf("unseal: HTTP %d", c)
	}
	r.h.reset()
	r.pause("S1", "r3", "POST", "https://shop.test/c", "a=3")
	r.held(t, 1)
	// A fork's rebind resets the book and then lifts the parent's seal.
	if c := r.seal(`{"sealed":true,"by":"checkpoint"}`); c != http.StatusOK {
		t.Fatalf("checkpoint seal: HTTP %d", c)
	}
	r.h.reset()
	r.pause("S1", "r4", "POST", "https://shop.test/d", "a=4")
	r.held(t, 1)
	if c := r.seal(`{"sealed":true,"by":"someone"}`); c != http.StatusBadRequest {
		t.Fatalf("unknown decider: HTTP %d", c)
	}
}

// A live checkpoint's source keeps running, so its seal (ifIdle) must not
// reject what is held: it answers 412 naming the pending action, seals
// nothing, and the request can still be decided; once nothing is pending it
// seals, and the unseal after the snapshot lets the source hold again.
func TestSafeLiveCheckpointSealKeepsHeldRequests(t *testing.T) {
	r := newSafeRig(t, contract.SafeActions{Mode: "hold", TimeoutMS: 60000}, nil, nil)
	r.pause("S1", "r1", "POST", "https://shop.test/a", "a=1")
	a := r.held(t, 1)[0]
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/x/seal", strings.NewReader(`{"sealed":true,"by":"checkpoint","ifIdle":true}`))
	r.h.serve(w, req, req.URL.EscapedPath())
	if w.Code != http.StatusPreconditionFailed || !strings.Contains(w.Body.String(), a.ID) {
		t.Fatalf("seal with a held request: HTTP %d %s", w.Code, w.Body)
	}
	if l := r.h.list(contract.ActionPending); len(l) != 1 || l[0].ID != a.ID {
		t.Fatalf("after the refused seal %+v", r.h.list(""))
	}
	if _, err := r.h.decide(a.ID, contract.ActionDecision{Decision: "reject", By: "api"}); err != nil {
		t.Fatalf("decide after the refused seal: %v", err)
	}
	r.answer(t, "S1", "r1")
	if c := r.seal(`{"sealed":true,"by":"checkpoint","ifIdle":true}`); c != http.StatusOK {
		t.Fatalf("idle seal: HTTP %d", c)
	}
	if c := r.seal(`{"sealed":false}`); c != http.StatusOK {
		t.Fatalf("unseal: HTTP %d", c)
	}
	r.pause("S1", "r2", "POST", "https://shop.test/b", "a=2")
	r.held(t, 1)
	for _, bad := range []string{`{"sealed":true,"by":"session_end","ifIdle":true}`, `{"sealed":false,"ifIdle":true}`} {
		if c := r.seal(bad); c != http.StatusBadRequest {
			t.Errorf("%s: HTTP %d", bad, c)
		}
	}
}

// The model also showed a fork inheriting an approval's ticket and sending
// the approved request a second time at the browser stage: a checkpoint
// seal returns only once every approved request has reached the browser.
func TestSafeCheckpointSealWaitsForApprovedRequests(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	r.pause("S1", "r1", "POST", "https://shop.test/checkout", "item=kettle")
	a := r.held(t, 1)[0]
	if _, err := r.h.decide(a.ID, contract.ActionDecision{Decision: "approve", By: "api"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- r.seal(`{"sealed":true,"by":"checkpoint"}`) }()
	select {
	case c := <-done:
		t.Fatalf("seal answered HTTP %d before the approved request reached the browser stage", c)
	case <-time.After(300 * time.Millisecond):
	}
	r.pause("", "b1", "POST", "https://shop.test/checkout", "item=kettle")
	if got := describe(r.answer(t, "", "b1")); got != "Fetch.continueRequest" {
		t.Fatalf("browser stage of the approved request answered %q", got)
	}
	select {
	case c := <-done:
		if c != http.StatusOK {
			t.Fatalf("seal: HTTP %d", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("seal did not return once the ticket was used")
	}
}

// controlRig is a safe hold that reports to a fake control plane as
// ses_src.
func controlRig(t *testing.T, handle http.HandlerFunc) (*state, *safeHold) {
	t.Helper()
	srv := httptest.NewServer(handle)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	st := newState(config.Agent{ID: "ses_src", Token: "tok_src", Control: u}, t.TempDir())
	h, err := newSafeHold(context.Background(), st, &contract.SafeActions{Mode: "hold"})
	if err != nil || h == nil {
		t.Fatalf("hold: %v", err)
	}
	return st, h
}

// BugReportIdentity: a report queued for the source session was posted as
// whoever the agent was at send time, so a fork rebound in between (the
// gap between the generation check and the post) filed its parent's record
// under the fork. A report goes to the session it was queued for.
func TestSafeReportGoesToItsOwnSession(t *testing.T) {
	var mu sync.Mutex
	var got []string
	st, h := controlRig(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	h.enqueue(contract.ActionReport{Action: contract.Action{ID: "act_1", Status: contract.ActionApproved}})
	st.setIdentity(identity{ID: "ses_fork", Token: "tok_fork"})
	if err := h.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0] != "/internal/v1/sessions/ses_src/actions Bearer tok_src" {
		t.Fatalf("posted %q", got)
	}
}

// BugDroppedReport: a record the control plane could not take five times
// in a row was dropped, and at session end the control plane closed a
// request the agent had sent as gone. It is sent again until it lands.
func TestSafeReportRetriedUntilStored(t *testing.T) {
	var fails atomic.Int32
	fails.Store(6)
	stored := make(chan string, 8)
	_, h := controlRig(t, func(w http.ResponseWriter, r *http.Request) {
		if fails.Add(-1) >= 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		stored <- r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.run(ctx)
	h.enqueue(contract.ActionReport{Action: contract.Action{ID: "act_sent", Status: contract.ActionApproved, Outcome: "sent"}})
	select {
	case <-stored:
	case <-time.After(15 * time.Second):
		t.Fatal("the approved record was never stored")
	}
}

// reportsTo makes r's reports go to a recorder of "session status" lines;
// it is called before the rig holds anything.
func (r *safeRig) reportsTo(fail *atomic.Bool) func() []string {
	var mu sync.Mutex
	var got []string
	r.h.report = func(_ context.Context, to identity, rep contract.ActionReport) error {
		if fail != nil && fail.Load() {
			return errors.New("control plane unavailable")
		}
		mu.Lock()
		defer mu.Unlock()
		got = append(got, to.ID+" "+rep.Action.Status+"/"+rep.Action.Outcome)
		return nil
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

// BugCheckpointReports (the reviewer's model, where the snapshot ends the
// source sandbox): a record still queued when the seal answered was lost
// with the source, and the control plane later closed a request the agent
// had sent as gone. A checkpoint seal waits until every record is stored.
func TestSafeCheckpointSealWaitsForReports(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	var down atomic.Bool
	down.Store(true)
	stored := r.reportsTo(&down)
	r.pause("", "b1", "POST", "https://shop.test/checkout", "item=kettle")
	a := r.held(t, 1)[0]
	if _, err := r.h.decide(a.ID, contract.ActionDecision{Decision: "approve", By: "api"}); err != nil {
		t.Fatal(err)
	}
	if got := describe(r.answer(t, "", "b1")); got != "Fetch.continueRequest" {
		t.Fatalf("approved request answered %q", got)
	}
	done := make(chan int, 1)
	go func() { done <- r.seal(`{"sealed":true,"by":"checkpoint"}`) }()
	select {
	case c := <-done:
		t.Fatalf("seal answered HTTP %d before the sent record was stored", c)
	case <-time.After(400 * time.Millisecond):
	}
	down.Store(false)
	select {
	case c := <-done:
		if c != http.StatusOK {
			t.Fatalf("seal: HTTP %d", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("seal did not return once the records were stored")
	}
	if got := stored(); len(got) == 0 || got[len(got)-1] != "ses_safe approved/sent" {
		t.Fatalf("stored %q", got)
	}
}

// BugForkCopy (the reviewer's fork model): before the rebind, a fork's
// page could hold a request, and its refused record went to the parent
// session. While a checkpoint seals the book, new records are held back:
// the fork drops them at the rebind, and only then holds as itself.
func TestSafeSealedForkReportsNothingAsItsParent(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	got := r.reportsTo(nil)
	if c := r.seal(`{"sealed":true,"by":"checkpoint"}`); c != http.StatusOK {
		t.Fatalf("seal: HTTP %d", c)
	}
	r.pause("S1", "r1", "POST", "https://shop.test/a", "a=1")
	if a := describe(r.answer(t, "S1", "r1")); a != refusedPage {
		t.Fatalf("a hold in the sealed copy answered %q", a)
	}
	time.Sleep(200 * time.Millisecond)
	if g := got(); len(g) != 0 {
		t.Fatalf("the sealed copy reported %q", g)
	}
	r.h.resetAs(func() { r.h.st.setIdentity(identity{ID: "ses_fork", Token: "tok_fork"}) })
	r.pause("S1", "r2", "POST", "https://shop.test/b", "a=2")
	r.held(t, 1)
	deadline := time.Now().Add(5 * time.Second)
	for len(got()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	for _, g := range got() {
		if g != "ses_fork pending/" {
			t.Fatalf("after the rebind reported %q", got())
		}
	}
}

// A failed checkpoint's unseal reports what the seal held back; a session
// end's seal is not lifted by an unseal.
func TestSafeUnsealReportsHeldBackAndKeepsSessionEnd(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	got := r.reportsTo(nil)
	if c := r.seal(`{"sealed":true,"by":"checkpoint"}`); c != http.StatusOK {
		t.Fatalf("seal: HTTP %d", c)
	}
	r.pause("S1", "r1", "POST", "https://shop.test/a", "a=1")
	r.answer(t, "S1", "r1")
	if c := r.seal(`{"sealed":false}`); c != http.StatusOK {
		t.Fatalf("unseal: HTTP %d", c)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(got()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if g := got(); len(g) != 1 || g[0] != "ses_safe rejected/refused" {
		t.Fatalf("after the unseal reported %q", g)
	}
	if c := r.seal(`{"sealed":true,"by":"session_end"}`); c != http.StatusOK {
		t.Fatalf("session-end seal: HTTP %d", c)
	}
	if c := r.seal(`{"sealed":false}`); c != http.StatusConflict {
		t.Fatalf("unseal of a session end's seal: HTTP %d", c)
	}
	r.pause("S1", "r2", "POST", "https://shop.test/b", "a=2")
	if a := describe(r.answer(t, "S1", "r2")); a != refusedPage {
		t.Fatalf("a hold after the session ended answered %q", a)
	}
}

// blockedRelease is a release whose Continue returns only once out is closed.
type blockedRelease struct{ in, out chan struct{} }

func (b blockedRelease) Continue() error { close(b.in); <-b.out; return nil }
func (b blockedRelease) Fail() error     { return nil }

// A drained that ignored requests still being released passed every other
// test (review of #38, mutation "noreleasing"): an approval whose Continue
// has not returned keeps a checkpoint seal waiting.
func TestSafeCheckpointSealWaitsForRelease(t *testing.T) {
	r := newSafeRig(t, holdAll, nil, nil)
	rel := blockedRelease{in: make(chan struct{}), out: make(chan struct{})}
	a := r.h.book.Hold(contract.Action{SessionID: "ses_safe", Method: "POST", URL: "https://shop.test/pay"}, safeaction.Hold, "", rel)
	go func() { _, _ = r.h.decide(a.ID, contract.ActionDecision{Decision: "approve", By: "api"}) }()
	<-rel.in
	done := make(chan int, 1)
	go func() { done <- r.seal(`{"sealed":true,"by":"checkpoint"}`) }()
	select {
	case c := <-done:
		t.Fatalf("seal answered HTTP %d while an approval was being released", c)
	case <-time.After(300 * time.Millisecond):
	}
	close(rel.out)
	select {
	case c := <-done:
		if c != http.StatusOK {
			t.Fatalf("seal: HTTP %d", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("seal did not return once the release ended")
	}
}
