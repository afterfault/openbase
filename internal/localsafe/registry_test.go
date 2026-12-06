// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localsafe

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/onscreen"
	"github.com/afterfault/openbase/internal/safeaction"
)

type fakeRelease struct{ continued, failed int }

func (f *fakeRelease) Continue() error { f.continued++; return nil }
func (f *fakeRelease) Fail() error     { f.failed++; return nil }

// fakeBrowser answers every CDP command on its end of a pipe with an empty
// result, as a browser with no targets does.
func fakeBrowser(t *testing.T) (net.Conn, *atomic.Int32) {
	t.Helper()
	ours, theirs := net.Pipe()
	var calls atomic.Int32
	go func() {
		r := bufio.NewReader(theirs)
		for {
			b, err := r.ReadBytes(0)
			if err != nil {
				return
			}
			var m struct {
				ID        int64  `json:"id"`
				SessionID string `json:"sessionId,omitempty"`
			}
			_ = json.Unmarshal(b[:len(b)-1], &m)
			calls.Add(1)
			out, _ := json.Marshal(map[string]any{"id": m.ID, "sessionId": m.SessionID, "result": map[string]any{}})
			if _, err := theirs.Write(append(out, 0)); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { _ = theirs.Close() })
	return ours, &calls
}

// testRegistry is a registry with one guarded browser, profile "p", and
// the confirmation page answering what answer says.
func testRegistry(t *testing.T) (*Registry, *atomic.Int32, *string) {
	t.Helper()
	dir := t.TempDir()
	if err := writePolicy(dir, `{"mode":"hold"}`); err != nil {
		t.Fatal(err)
	}
	r := NewRegistry(dir)
	answer := "reject"
	r.Confirm = func(_ context.Context, _ string, req onscreen.ConfirmRequest) (onscreen.ConfirmAnswer, error) {
		if req.Timeout <= 0 || req.Action.ID == "" || req.Asked == "" {
			t.Errorf("confirmation without what to show: %+v", req)
		}
		switch answer {
		case "approve", "reject":
			return onscreen.ConfirmAnswer{Decision: answer, How: answer}, nil
		}
		return onscreen.ConfirmAnswer{How: answer}, nil
	}
	conn, _ := fakeBrowser(t)
	var kills atomic.Int32
	if _, err := r.Guard(t.Context(), "p", conn, func() { kills.Add(1) }); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r, &kills, &answer
}

// hold holds a POST in browser context id the way the interceptor does.
func hold(t *testing.T, r *Registry, id string) (string, *fakeRelease) {
	t.Helper()
	g := r.guards["p"]
	v, rule, warnings := g.classify(id, true, "POST", "https://shop.test/checkout", nil)
	if v == safeaction.Allow {
		t.Fatalf("the policy allows a POST in %q", id)
	}
	g.mu.Lock()
	s := g.scope(id)
	g.mu.Unlock()
	rel := &fakeRelease{}
	a := s.book.Hold(safeaction.Record(safeaction.Request{Method: "POST", URL: "https://shop.test/checkout", ResourceType: "Document"}, rule, warnings), v, "tab", rel)
	if a.Status != contract.ActionPending {
		t.Fatalf("held: %+v", a)
	}
	return a.ID, rel
}

// A context no session claimed is held as the person's policy says, and
// openbase b sees it; only the person's click on the screen decides it.
func TestRegistryUnclaimedAndPersonDecides(t *testing.T) {
	r, _, answer := testRegistry(t)
	ctx := t.Context()
	id, rel := hold(t, r, "ctxB")
	all := r.List(contract.ActionPending)
	if len(all) != 1 || all[0].Owner != unclaimed {
		t.Fatalf("list: %+v", all)
	}
	*answer = "closed"
	a, err := r.Decide(ctx, id, "openbase b approve", "", "")
	if !errors.Is(err, ErrNoAnswer) || a.Status != contract.ActionPending || rel.continued+rel.failed != 0 {
		t.Fatalf("page closed: %+v %v", a, err)
	}
	*answer = "timeout"
	if _, err := r.Decide(ctx, id, "openbase b approve", "", ""); !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("page timed out: %v", err)
	}
	*answer = "approve"
	l, err := r.Decide(ctx, id, "openbase b approve", "", "ok")
	if err != nil || l.Status != contract.ActionApproved || l.DecidedBy != DecidedByPerson || rel.continued != 1 {
		t.Fatalf("approve: %+v %v %+v", l, err, rel)
	}
	if l, err = r.Decide(ctx, id, "openbase b reject", "", ""); !errors.Is(err, safeaction.ErrDecided) || l.Status != contract.ActionApproved {
		t.Fatalf("decide twice: %+v %v", l, err)
	}
	if _, err := r.Decide(ctx, "act_000000000000", "openbase b reject", "", ""); !errors.Is(err, safeaction.ErrUnknown) {
		t.Fatalf("unknown: %v", err)
	}
}

// What an MCP session asks for cannot loosen the person's policy: its
// allow rule releases nothing, approve_action stays off, and its reject
// (which only tightens) is direct.
func TestRegistrySessionOnlyTightens(t *testing.T) {
	r, _, answer := testRegistry(t)
	ctx := t.Context()
	loose := &contract.SafeActions{Mode: "off"}
	if rep, err := r.Serve(ctx, 1, "p", &local.SafeRequest{Do: "enable", Context: "ctx1", Session: "local", Owner: "agent", Settings: loose}); err != nil || rep.Settings == nil || rep.Settings.Mode != "hold" || len(rep.Notes) != 1 {
		t.Fatalf("mode off: %+v %v", rep, err)
	}
	loose = &contract.SafeActions{Mode: "hold", MCPApprove: true, OnTimeout: "approve", Rules: []contract.SafeRule{{Action: "allow", Methods: []string{"POST"}}}}
	rep, err := r.Serve(ctx, 1, "p", &local.SafeRequest{Do: "enable", Context: "ctx1", Session: "local", Owner: "agent", Settings: loose})
	if err != nil || rep.Settings.MCPApprove || rep.Settings.OnTimeout != "reject" || len(rep.Notes) != 3 {
		t.Fatalf("enable: %+v %v", rep, err)
	}
	id, rel := hold(t, r, "ctx1")
	if _, err := r.Serve(ctx, 2, "p", &local.SafeRequest{Do: "list", Hold: rep.Hold}); err == nil {
		t.Fatal("another connection listed the hold")
	}
	if _, err := r.Serve(ctx, 2, "p", &local.SafeRequest{Do: "enable", Context: "ctx1"}); err == nil {
		t.Fatal("another connection claimed the same context")
	}
	*answer = "approve"
	_, err = r.Serve(ctx, 1, "p", &local.SafeRequest{Do: "decide", Hold: rep.Hold, Action: id, Decision: &contract.ActionDecision{Decision: "approve", By: "person"}})
	if err == nil || !strings.Contains(err.Error(), "approve_action is off") || rel.continued != 0 {
		t.Fatalf("agent approve: %v %+v", err, rel)
	}
	d, err := r.Serve(ctx, 1, "p", &local.SafeRequest{Do: "decide", Hold: rep.Hold, Action: id, Decision: &contract.ActionDecision{Decision: "reject", By: "person"}})
	if err != nil || d.Action.Status != contract.ActionRejected || d.Action.DecidedBy != decidedByAgent || rel.failed != 1 {
		t.Fatalf("agent reject: %+v %v", d, err)
	}
	// Leaving gives the context back to the person's policy: it is still held.
	id2, rel2 := hold(t, r, "ctx1")
	r.Left(1)
	if rel2.failed != 1 {
		t.Fatalf("leaving left %s pending", id2)
	}
	if _, rel3 := hold(t, r, "ctx1"); rel3 == nil || r.List(contract.ActionPending)[0].Owner != unclaimed {
		t.Fatal("after the session left, the context is not held as the person's policy says")
	}
}

// With the person's mcpApprove, approve_action still only asks: the person
// on the screen decides.
func TestRegistryMCPApproveAsksThePerson(t *testing.T) {
	r, _, answer := testRegistry(t)
	ctx := t.Context()
	if err := writePolicy(r.dir, `{"mode":"hold","mcpApprove":true}`); err != nil {
		t.Fatal(err)
	}
	rep, err := r.Serve(ctx, 1, "p", &local.SafeRequest{Do: "enable", Context: "c", Settings: &contract.SafeActions{Mode: "hold", MCPApprove: true}})
	if err != nil || !rep.Settings.MCPApprove {
		t.Fatalf("enable: %+v %v", rep, err)
	}
	id, rel := hold(t, r, "c")
	*answer = "reject"
	d, err := r.Serve(ctx, 1, "p", &local.SafeRequest{Do: "decide", Hold: rep.Hold, Action: id, Decision: &contract.ActionDecision{Decision: "approve"}})
	if err != nil || d.Action.Status != contract.ActionRejected || d.Action.DecidedBy != DecidedByPerson || rel.continued != 0 {
		t.Fatalf("person rejected the agent's approve: %+v %v", d, err)
	}
}

// When the interceptor's connection ends, the browser is killed and every
// held request is closed as failed: nothing is sent, and nothing more is
// guarded.
func TestRegistryGuardLost(t *testing.T) {
	r, kills, _ := testRegistry(t)
	rep, err := r.Serve(t.Context(), 1, "p", &local.SafeRequest{Do: "enable", Context: "c"})
	if err != nil {
		t.Fatal(err)
	}
	_, rel := hold(t, r, "c")
	_, rel2 := hold(t, r, "other")
	r.guards["p"].raw.Close()
	deadline := time.Now().Add(5 * time.Second)
	for kills.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if kills.Load() != 1 || rel.continued+rel2.continued != 0 {
		t.Fatalf("kills %d, released %+v %+v", kills.Load(), rel, rel2)
	}
	for _, a := range r.List("") {
		if a.Status != contract.ActionGone || a.Outcome != "failed" {
			t.Fatalf("after the interceptor stopped: %+v", a)
		}
	}
	if _, err := r.Serve(t.Context(), 1, "p", &local.SafeRequest{Do: "list", Hold: rep.Hold}); !errors.Is(err, ErrGone) {
		t.Fatalf("list: %v", err)
	}
	if _, err := r.Serve(t.Context(), 1, "p", &local.SafeRequest{Do: "enable", Context: "c"}); err == nil {
		t.Fatal("a stopped interceptor took a session")
	}
}

func writePolicy(dir, s string) error {
	return os.WriteFile(filepath.Join(dir, PolicyFile), []byte(s), 0o600)
}
