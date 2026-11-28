// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"slices"
	"testing"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func TestBlockResourcesPersist(t *testing.T) {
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
	on, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2", BlockResources: []string{"image", "font"}})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Lookup(ctx, on.ID); err != nil || !slices.Equal(got.BlockResources, []string{"image", "font"}) {
		t.Fatalf("blockResources did not persist: %v %v", got.BlockResources, err)
	}
	off, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Lookup(ctx, off.ID); err != nil || len(got.BlockResources) != 0 {
		t.Fatalf("default must block nothing: %v %v", got.BlockResources, err)
	}
}
