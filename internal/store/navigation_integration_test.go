// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func TestNavigationPoliciesAndViolations(t *testing.T) {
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
	if r, err := s.NavigationPolicy(ctx, p.ID); r != nil || err != nil {
		t.Fatalf("policy before any: %+v %v", r, err)
	}
	if err := s.DeleteNavigationPolicy(ctx, p.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("delete missing: %v", err)
	}
	c1, u1, err := s.SetNavigationPolicy(ctx, p.ID, contract.NavigationRules{BlockedDomains: []string{"a.test"}, Downloads: "block"})
	if err != nil || !c1.Equal(u1) {
		t.Fatalf("set: %v %v %v", c1, u1, err)
	}
	c2, u2, err := s.SetNavigationPolicy(ctx, p.ID, contract.NavigationRules{AllowedDomains: []string{"b.test"}, MaxDownloadBytes: 10})
	if err != nil || !c2.Equal(c1) || u2.Before(u1) {
		t.Fatalf("replace: %v %v %v", c2, u2, err)
	}
	if r, err := s.NavigationPolicy(ctx, p.ID); err != nil || r == nil || r.AllowedDomains[0] != "b.test" || len(r.BlockedDomains) != 0 || r.MaxDownloadBytes != 10 {
		t.Fatalf("read back %+v %v", r, err)
	}
	if err := s.DeleteNavigationPolicy(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.NavigationPolicy(ctx, p.ID); r != nil {
		t.Fatal("policy survived delete")
	}

	r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	batch := func(n int, prefix string) []contract.NavigationViolation {
		var v []contract.NavigationViolation
		for i := range n {
			v = append(v, contract.NavigationViolation{At: now.Add(time.Duration(i) * time.Millisecond), Kind: "url", Source: "browser", Target: prefix + strings.Repeat("x", i), Rule: "r"})
		}
		return v
	}
	if n, err := s.AddNavigationViolations(ctx, r.ID, batch(3, "a"), 2, 5); err != nil || n != 3 {
		t.Fatalf("first batch %d %v", n, err)
	}
	if n, err := s.AddNavigationViolations(ctx, r.ID, batch(4, "b"), 0, 5); err != nil || n != 2 {
		t.Fatalf("second batch %d %v", n, err)
	}
	got, dropped, err := s.NavigationViolations(ctx, r.ID)
	if err != nil || len(got) != 5 || dropped != 4 {
		t.Fatalf("got %d dropped %d %v", len(got), dropped, err)
	}
	if !got[0].At.Equal(now) || got[0].Target != "a" || got[3].Target != "b" || got[4].Target != "bx" {
		t.Fatalf("order or values %+v", got)
	}
	// The table checks reject what the API must never store.
	if _, err := s.AddNavigationViolations(ctx, r.ID, []contract.NavigationViolation{{At: now, Kind: "other", Source: "proxy", Target: "x"}}, 0, 100); err == nil {
		t.Fatal("unknown kind stored")
	}
	if _, err := s.Finish(ctx, r.ID, store.Completed, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Expire(ctx, time.Now().Add(time.Hour), 10); err != nil {
		t.Fatal(err)
	}
	if got, dropped, err := s.NavigationViolations(ctx, r.ID); err != nil || len(got) != 0 || dropped != 0 {
		t.Fatalf("purge left %d, %d, %v", len(got), dropped, err)
	}
}
