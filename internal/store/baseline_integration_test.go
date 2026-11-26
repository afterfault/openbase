// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func TestSaveBaselineMergesAndDeletesSuperseded(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	p, err := s.CreateProject(ctx, "visual", 1)
	if err != nil {
		t.Fatal(err)
	}
	art := func(n int) string {
		a, err := s.CreateArtifact(ctx, store.Artifact{ID: fmt.Sprintf("art-%d", n), ProjectID: p, Kind: "screenshot", Name: "x.png", ContentType: "image/png", Size: 1})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	a1, a2, a3 := art(1), art(2), art(3)
	if removed, total, err := s.SaveBaseline(ctx, p, "home", []store.Shot{{Shot: "desktop", ArtifactID: a1, Width: 1, Height: 1}, {Shot: "mobile", ArtifactID: a2, Width: 1, Height: 1}}); err != nil || len(removed) != 0 || total != 2 {
		t.Fatalf("first save: %v %d %v", removed, total, err)
	}
	removed, total, err := s.SaveBaseline(ctx, p, "home", []store.Shot{{Shot: "desktop", ArtifactID: a3, Width: 2, Height: 2}})
	if err != nil || !slices.Equal(removed, []string{a1}) || total != 2 {
		t.Fatalf("replace one shot: removed %v total %d %v", removed, total, err)
	}
	if _, err := s.Artifact(ctx, p, a1); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("superseded artifact still recorded: %v", err)
	}
	if _, err := s.Artifact(ctx, p, a2); err != nil {
		t.Fatalf("kept shot's artifact was deleted: %v", err)
	}

	// Concurrent saves of different shots to one set both land.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		id := art(10 + i)
		wg.Go(func() {
			_, _, err := s.SaveBaseline(ctx, p, "home", []store.Shot{{Shot: fmt.Sprintf("label-%d", i), ArtifactID: id, Width: 1, Height: 1}})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	shots, err := s.Baseline(ctx, p, "home")
	if err != nil || len(shots) != 10 {
		t.Fatalf("after concurrent saves: %d shots, %v", len(shots), err)
	}
}
