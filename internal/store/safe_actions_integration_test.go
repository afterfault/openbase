// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func TestSafeActionRecords(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, _ := auth.NewAPIKey()
	if err := s.Bootstrap(ctx, auth.Digest(key), 4); err != nil {
		t.Fatal(err)
	}
	p, err := s.Authenticate(ctx, auth.Digest(key))
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	act := func(id, status string) contract.Action {
		return contract.Action{ID: id, Status: status, Method: "POST", URL: "https://shop.test/checkout", Summary: "s", CreatedAt: now, UpdatedAt: now}
	}
	shot := []byte{0xFF, 0xD8, 0xFF, 1}
	put := func(a contract.Action, b []byte, limit int) (string, string) {
		t.Helper()
		before, after, err := s.PutSafeAction(ctx, r.ID, a, b, limit)
		if err != nil {
			t.Fatal(err)
		}
		return before, after
	}
	if b, a := put(act("act_000000000001", contract.ActionPending), nil, 2); b != "" || a != contract.ActionPending {
		t.Fatalf("new %q %q", b, a)
	}
	if b, a := put(act("act_000000000001", contract.ActionApproved), nil, 2); b != contract.ActionPending || a != contract.ActionApproved {
		t.Fatalf("decide %q %q", b, a)
	}
	// A late pending report with the screenshot keeps the decision.
	if b, a := put(act("act_000000000001", contract.ActionPending), shot, 2); b != contract.ActionApproved || a != contract.ActionApproved {
		t.Fatalf("late detail %q %q", b, a)
	}
	// A different decision afterwards is ignored.
	if _, a := put(act("act_000000000001", contract.ActionRejected), nil, 2); a != contract.ActionApproved {
		t.Fatalf("second decision stored: %q", a)
	}
	if got, err := s.SafeAction(ctx, r.ID, "act_000000000001"); err != nil || got.Status != contract.ActionApproved {
		t.Fatalf("read %+v %v", got, err)
	}
	if b, err := s.SafeActionScreenshot(ctx, r.ID, "act_000000000001"); err != nil || len(b) != len(shot) {
		t.Fatalf("screenshot %d %v", len(b), err)
	}
	put(act("act_000000000002", contract.ActionBlocked), nil, 2)
	if _, _, err := s.PutSafeAction(ctx, r.ID, act("act_000000000003", contract.ActionPending), nil, 2); !errors.Is(err, store.ErrActionLimit) {
		t.Fatalf("over the limit: %v", err)
	}
	if _, _, err := s.PutSafeAction(ctx, r.ID, act("act_../x", contract.ActionPending), nil, 9); err == nil {
		t.Fatal("bad id stored")
	}
	all, err := s.SafeActions(ctx, r.ID, "")
	if err != nil || len(all) != 2 || all[0].ID != "act_000000000001" || all[1].ID != "act_000000000002" {
		t.Fatalf("list %+v %v", all, err)
	}
	if blocked, _ := s.SafeActions(ctx, r.ID, contract.ActionBlocked); len(blocked) != 1 {
		t.Fatalf("filter %+v", blocked)
	}
	if _, err := s.SafeActionScreenshot(ctx, r.ID, "act_000000000002"); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("missing screenshot: %v", err)
	}
	if _, err := s.Finish(ctx, r.ID, store.Completed, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Expire(ctx, time.Now().Add(time.Hour), 10); err != nil {
		t.Fatal(err)
	}
	if left, err := s.SafeActions(ctx, r.ID, ""); err != nil || len(left) != 0 {
		t.Fatalf("purge left %d %v", len(left), err)
	}
}

// The holds a session leaves pending when it ends, cleanly or not, are
// closed by the control plane, once, without the agent's help (review of
// PR #30: they stayed pending forever).
func TestSafeActionsClosedAtSessionEnd(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, _ := auth.NewAPIKey()
	if err := s.Bootstrap(ctx, auth.Digest(key), 4); err != nil {
		t.Fatal(err)
	}
	p, err := s.Authenticate(ctx, auth.Digest(key))
	if err != nil {
		t.Fatal(err)
	}
	admit := func(onTimeout string) string {
		t.Helper()
		r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2",
			Observe: store.ObserveOptions{SafeActions: &contract.SafeActions{Mode: contract.SafeHold, TimeoutMS: 60000, OnTimeout: onTimeout}}})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	put := func(session, id, status string) {
		t.Helper()
		a := contract.Action{ID: id, Status: status, Method: "POST", URL: "https://shop.test/checkout", Summary: "s", CreatedAt: now, UpdatedAt: now}
		if _, _, err := s.PutSafeAction(ctx, session, a, nil, 10); err != nil {
			t.Fatal(err)
		}
	}
	ended, approving, running := admit("reject"), admit("approve"), admit("reject")
	put(ended, "act_00000000000a", contract.ActionPending)
	put(ended, "act_00000000000b", contract.ActionApproved)
	put(approving, "act_00000000000c", contract.ActionPending)
	put(running, "act_00000000000d", contract.ActionPending)
	for _, id := range []string{ended, approving} {
		if _, err := s.Finish(ctx, id, store.Failed, contract.FailureLost, "lost"); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.CloseEndedSafeActions(ctx, time.Hour, 100); err != nil || len(got) != 0 {
		t.Fatalf("closed inside the grace: %+v %v", got, err)
	}
	got, err := s.CloseEndedSafeActions(ctx, 0, 100)
	if err != nil || len(got) != 2 {
		t.Fatalf("closed %+v %v", got, err)
	}
	byID := map[string]store.ClosedAction{}
	for _, c := range got {
		byID[c.Action.ID] = c
	}
	if c := byID["act_00000000000a"]; c.Project != p.ID || c.Action.Status != contract.ActionRejected || c.Action.DecidedBy != store.SessionEndDecider || c.Action.DecidedAt == nil || c.Action.SessionID != ended {
		t.Fatalf("reject session %+v", c)
	}
	if c := byID["act_00000000000c"]; c.Action.Status != contract.ActionGone || c.Action.Outcome != "gone" {
		t.Fatalf("approve session %+v", c)
	}
	if again, err := s.CloseEndedSafeActions(ctx, 0, 100); err != nil || len(again) != 0 {
		t.Fatalf("closed twice: %+v %v", again, err)
	}
	if a, _ := s.SafeAction(ctx, ended, "act_00000000000a"); a.Status != contract.ActionRejected || a.DecidedBy != store.SessionEndDecider {
		t.Fatalf("stored %+v", a)
	}
	if a, _ := s.SafeAction(ctx, ended, "act_00000000000b"); a.Status != contract.ActionApproved {
		t.Fatalf("decided record changed: %+v", a)
	}
	if a, _ := s.SafeAction(ctx, running, "act_00000000000d"); a.Status != contract.ActionPending {
		t.Fatalf("running session's hold closed: %+v", a)
	}
	// A late agent report changes nothing: decisions are final.
	if _, after, err := s.PutSafeAction(ctx, ended, contract.Action{ID: "act_00000000000a", Status: contract.ActionApproved, Method: "POST", URL: "https://shop.test/x", Summary: "s", CreatedAt: now, UpdatedAt: now}, nil, 10); err != nil || after != contract.ActionRejected {
		t.Fatalf("late report %q %v", after, err)
	}
}
