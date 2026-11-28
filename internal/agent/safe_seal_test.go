// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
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
	if got := describe(r.answer(t, "S1", "r1")); got != "Fetch.failRequest BlockedByClient" {
		t.Fatalf("held request answered %q", got)
	}
	if l := r.h.list(contract.ActionRejected); len(l) != 1 || l[0].DecidedBy != "session_end" || l[0].Outcome != "refused" {
		t.Fatalf("after the seal %+v", r.h.list(""))
	}
	r.pause("S1", "r2", "POST", "https://shop.test/b", "a=2")
	if got := describe(r.answer(t, "S1", "r2")); got != "Fetch.failRequest BlockedByClient" || len(r.h.list(contract.ActionPending)) != 0 {
		t.Fatalf("a hold while sealed: %q %+v", got, r.h.list(""))
	}
	if c := r.seal(`{"sealed":false}`); c != http.StatusOK {
		t.Fatalf("unseal: HTTP %d", c)
	}
	r.pause("S1", "r3", "POST", "https://shop.test/c", "a=3")
	r.held(t, 1)
	// A fork's rebind resets the book, which lifts the parent's seal.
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
