// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localsafe

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/local"
	"github.com/afterfault/openbase/internal/safeaction"
)

type fakeRelease struct{ continued, failed int }

func (f *fakeRelease) Continue() error { f.continued++; return nil }
func (f *fakeRelease) Fail() error     { f.failed++; return nil }

// fakeStart is Start without a browser.
func fakeStart(t *testing.T) {
	t.Helper()
	old := start
	start = func(_ context.Context, _, contextID, session string, settings *contract.SafeActions) (*Hold, error) {
		n, err := safeaction.Normalize(settings)
		if err != nil {
			return nil, err
		}
		if n == nil {
			return nil, errors.New("mode off")
		}
		p, err := safeaction.Compile(n)
		if err != nil {
			return nil, err
		}
		h := &Hold{Session: session, Settings: *n, context: contextID, policy: p, targets: map[string]target{}}
		h.ctx, h.cancel = context.WithCancel(context.Background())
		h.book = safeaction.NewBook(p, time.Now, func(contract.ActionReport) {})
		return h, nil
	}
	t.Cleanup(func() { start = old })
}

func holdPost(t *testing.T, r *Registry, hold string) (string, *fakeRelease) {
	t.Helper()
	r.mu.Lock()
	h := r.holds[hold]
	r.mu.Unlock()
	rel := &fakeRelease{}
	rec := safeaction.Record(safeaction.Request{SessionID: h.Session, Method: "POST", URL: "https://shop.test/checkout", ResourceType: "Document"}, "", nil)
	a := h.book.Hold(rec, safeaction.Hold, "tab", rel)
	if a.Status != contract.ActionPending {
		t.Fatalf("held: %+v", a)
	}
	return a.ID, rel
}

// The MCP connection that enabled a hold lists and decides its records;
// another connection cannot; openbase b (List and Decide) sees them all;
// a connection that leaves ends its holds and rejects what they held.
func TestRegistry(t *testing.T) {
	fakeStart(t)
	r := NewRegistry()
	defer r.Close()
	ctx := t.Context()
	rep, err := r.Serve(ctx, 1, "ws://x", &local.SafeRequest{Do: "enable", Context: "ctx1", Session: "local", Owner: "client one", Settings: &contract.SafeActions{Mode: "hold"}})
	if err != nil {
		t.Fatal(err)
	}
	id, rel := holdPost(t, r, rep.Hold)
	if _, err := r.Serve(ctx, 2, "ws://x", &local.SafeRequest{Do: "list", Hold: rep.Hold}); err == nil {
		t.Fatal("another connection listed the hold")
	}
	got, err := r.Serve(ctx, 1, "ws://x", &local.SafeRequest{Do: "list", Hold: rep.Hold, Status: contract.ActionPending})
	if err != nil || len(got.Actions) != 1 || got.Actions[0].ID != id {
		t.Fatalf("list: %+v %v", got, err)
	}
	all := r.List(contract.ActionPending)
	if len(all) != 1 || all[0].Owner != "client one" {
		t.Fatalf("registry list: %+v", all)
	}
	a, err := r.Decide(id, contract.ActionDecision{Decision: "approve", By: "openbase b"})
	if err != nil || a.Status != contract.ActionApproved || rel.continued != 1 {
		t.Fatalf("approve: %+v %v, continued %d", a, err, rel.continued)
	}
	d, err := r.Serve(ctx, 1, "ws://x", &local.SafeRequest{Do: "decide", Hold: rep.Hold, Action: id, Decision: &contract.ActionDecision{Decision: "reject", By: "mcp"}})
	if err != nil || !d.Decided {
		t.Fatalf("decide twice: %+v %v", d, err)
	}
	if _, err := r.Decide("act_000000000000", contract.ActionDecision{Decision: "reject"}); !errors.Is(err, safeaction.ErrUnknown) {
		t.Fatalf("unknown: %v", err)
	}

	id2, rel2 := holdPost(t, r, rep.Hold)
	r.Left(2)
	if len(r.List(contract.ActionPending)) != 1 {
		t.Fatal("another connection leaving ended the hold")
	}
	r.Left(1)
	if rel2.failed != 1 || len(r.List("")) != 0 {
		t.Fatalf("after leaving: failed %d, %+v", rel2.failed, r.List(""))
	}
	_ = id2

	if _, err := r.Serve(ctx, 1, "ws://x", &local.SafeRequest{Do: "enable", Context: "c", Settings: &contract.SafeActions{Mode: "off"}}); err == nil {
		t.Fatal("mode off enabled a hold")
	}
}

// A hold whose interceptor stopped guards nothing: its owner hears so.
func TestRegistryGone(t *testing.T) {
	fakeStart(t)
	r := NewRegistry()
	defer r.Close()
	rep, err := r.Serve(t.Context(), 1, "ws://x", &local.SafeRequest{Do: "enable", Context: "c", Settings: &contract.SafeActions{Mode: "hold"}})
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.holds[rep.Hold].cancel()
	r.mu.Unlock()
	if _, err := r.Serve(t.Context(), 1, "ws://x", &local.SafeRequest{Do: "list", Hold: rep.Hold}); !errors.Is(err, ErrGone) {
		t.Fatalf("list after the interceptor stopped: %v", err)
	}
}
