// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func TestObserveChunksAndRetention(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, err := auth.NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Bootstrap(ctx, auth.Digest(key), 4); err != nil {
		t.Fatal(err)
	}
	p, err := s.Authenticate(ctx, auth.Digest(key))
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2", RecordSession: true})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Lookup(ctx, r.ID); err != nil || !got.RecordSession {
		t.Fatalf("record flag not read back: %+v, %v", got.RecordSession, err)
	}
	for i, c := range []struct {
		blob string
		size int64
		ok   bool
	}{{"b1", 60, true}, {"b2", 50, false}, {"b3", 40, true}} {
		ok, err := s.AddObserveChunk(ctx, r.ID, "console", c.blob, c.size, int64(i), 100)
		if err != nil || ok != c.ok {
			t.Fatalf("chunk %s: ok=%v err=%v, want %v", c.blob, ok, err, c.ok)
		}
	}
	if ids, err := s.ObserveChunks(ctx, r.ID, "console"); err != nil || len(ids) != 2 || ids[0] != "b1" || ids[1] != "b3" {
		t.Fatalf("chunks %v, %v", ids, err)
	}
	if n, err := s.ObserveDropped(ctx, r.ID); err != nil || n != 2 {
		t.Fatalf("dropped %d, %v", n, err)
	}
	if blobs, _, err := s.Expire(ctx, time.Now().Add(time.Hour), 10); err != nil || len(blobs) != 0 {
		t.Fatalf("a live session expired: %v, %v", blobs, err)
	}
	if _, err := s.Finish(ctx, r.ID, store.Completed, "", ""); err != nil {
		t.Fatal(err)
	}
	if blobs, _, err := s.Expire(ctx, time.Now().Add(-time.Hour), 10); err != nil || len(blobs) != 0 {
		t.Fatalf("a recent session expired: %v, %v", blobs, err)
	}
	blobs, _, err := s.Expire(ctx, time.Now().Add(time.Hour), 10)
	if err != nil || len(blobs) != 2 {
		t.Fatalf("expired blobs %v, %v", blobs, err)
	}
	if ids, _ := s.ObserveChunks(ctx, r.ID, "console"); len(ids) != 0 {
		t.Fatalf("chunks left after retention: %v", ids)
	}
	if blobs, _, err = s.Expire(ctx, time.Now().Add(time.Hour), 10); err != nil || len(blobs) != 0 {
		t.Fatalf("second sweep: %v, %v", blobs, err)
	}
}
