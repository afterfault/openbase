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

func TestExtendSession(t *testing.T) {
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
	r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2", Timeout: 60})
	if err != nil {
		t.Fatal(err)
	}
	if r.ActivityTimeoutSec != 0 {
		t.Fatalf("a new session must keep its fixed lifetime: %d", r.ActivityTimeoutSec)
	}

	// Turning on the idle window moves the end and records the window.
	end, err := s.ExtendSession(ctx, p.ID, r.ID, 1800, true)
	if err != nil {
		t.Fatal(err)
	}
	if left := time.Until(end); left < 1790*time.Second || left > 1810*time.Second {
		t.Fatalf("end not 1800 s out: %v", left)
	}
	got, err := s.Lookup(ctx, r.ID)
	if err != nil || got.ActivityTimeoutSec != 1800 || !got.ExpiresAt.Equal(end) {
		t.Fatalf("after extend: %+v %v", got, err)
	}

	// A shorter extension never pulls the end in, and without activity it
	// leaves the window alone.
	again, err := s.ExtendSession(ctx, p.ID, r.ID, 60, false)
	if err != nil || !again.Equal(end) {
		t.Fatalf("shorter extend moved the end: %v -> %v (%v)", end, again, err)
	}
	if got, _ := s.Lookup(ctx, r.ID); got.ActivityTimeoutSec != 1800 {
		t.Fatalf("window changed: %d", got.ActivityTimeoutSec)
	}

	// The end is capped at MaxSessionLifetime from creation.
	for range 6 {
		if end, err = s.ExtendSession(ctx, p.ID, r.ID, 21600, true); err != nil {
			t.Fatal(err)
		}
	}
	if limit := got.CreatedAt.Add(store.MaxSessionLifetime); end.After(limit.Add(time.Second)) {
		t.Fatalf("end %v past the cap %v", end, limit)
	}

	// Another project cannot extend it, and an ended session cannot be.
	other, err := s.CreateProject(ctx, "other", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExtendSession(ctx, other, r.ID, 60, false); !errors.Is(err, contract.ErrNotRunning) {
		t.Fatalf("cross-project extend: %v", err)
	}
	if _, err := s.Finish(ctx, r.ID, store.Completed, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExtendSession(ctx, p.ID, r.ID, 60, false); !errors.Is(err, contract.ErrNotRunning) {
		t.Fatalf("extend after end: %v", err)
	}
}
