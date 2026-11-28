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
