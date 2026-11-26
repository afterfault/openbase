// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"testing"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func TestReplayQueueAndDownloads(t *testing.T) {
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
	plain, _, _ := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2"})
	rec, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2", RecordSession: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{plain.ID, rec.ID} {
		if _, err := s.Finish(ctx, id, store.Completed, "", ""); err != nil {
			t.Fatal(err)
		}
		if err := s.QueueReplay(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := s.AddObserveChunk(ctx, rec.ID, "frames", "f1", 10, 0, 1000); err != nil || !ok {
		t.Fatalf("frames chunk: %v %v", ok, err)
	}
	if err := s.RequestMP4(ctx, rec.ID); err != nil {
		t.Fatal(err)
	}
	id, err := s.ClaimReplay(ctx)
	if err != nil || id != rec.ID {
		t.Fatalf("claimed %q, %v; want only the recorded session", id, err)
	}
	if next, _ := s.ClaimReplay(ctx); next != "" {
		t.Fatalf("claimed %q twice", next)
	}
	if err := s.ResetReplays(ctx); err != nil {
		t.Fatal(err)
	}
	if id, _ = s.ClaimReplay(ctx); id != rec.ID {
		t.Fatalf("interrupted render was not requeued: %q", id)
	}
	frames, err := s.SaveReplay(ctx, rec.ID, []store.ReplayPage{{Index: 0, TargetID: "T", URL: "https://example.com/", StartMs: 1, EndMs: 2, Playlist: "#EXTM3U\n", Segments: []string{"s0", "s1"}}})
	if err != nil || len(frames) != 1 || frames[0] != "f1" {
		t.Fatalf("frames to remove %v, %v", frames, err)
	}
	pages, err := s.ReplayPages(ctx, rec.ID)
	if err != nil || len(pages) != 1 || pages[0].MP4Status != "PENDING" || len(pages[0].Segments) != 2 {
		t.Fatalf("pages %+v, %v", pages, err)
	}
	next, ok, err := s.NextMP4(ctx)
	if err != nil || !ok || next.SessionID != rec.ID {
		t.Fatalf("next MP4 %+v %v %v", next, ok, err)
	}
	if err := s.FinishMP4(ctx, rec.ID, 0, "mp4blob"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.NextMP4(ctx); ok {
		t.Fatal("finished MP4 still queued")
	}
	if pages, _ = s.ReplayPages(ctx, rec.ID); pages[0].MP4Status != "COMPLETED" || pages[0].MP4CompletedAt == nil {
		t.Fatalf("after finish %+v", pages[0])
	}
}
