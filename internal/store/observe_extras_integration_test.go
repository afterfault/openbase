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

func observeProject(t *testing.T) (*store.Store, store.Project) {
	t.Helper()
	s, _ := storetest.Postgres(t)
	if err := s.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	key, _ := auth.NewAPIKey()
	if err := s.Bootstrap(t.Context(), auth.Digest(key), 4); err != nil {
		t.Fatal(err)
	}
	p, err := s.Authenticate(t.Context(), auth.Digest(key))
	if err != nil {
		t.Fatal(err)
	}
	return s, p
}

// Per-project map quotas hold, and retention removes maps recorded from
// sessions but keeps uploaded ones.
func TestResourceMapQuotaAndRetention(t *testing.T) {
	s, p := observeProject(t)
	ctx := t.Context()
	n := 0
	add := func(source string, bytes int64) (store.ResourceMap, error) {
		n++
		return s.AddResourceMap(ctx, store.ResourceMap{ProjectID: p.ID, Source: source, Entries: 1, Bytes: bytes, BlobID: "blob-" + string(rune('a'+n))}, 2, 100)
	}
	recorded, err := add("session", 60)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := add("har", 50); !errors.Is(err, store.ErrMapBytes) {
		t.Fatalf("over the byte quota: %v", err)
	}
	uploaded, err := add("har", 40)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := add("har", 0); !errors.Is(err, store.ErrMapCount) {
		t.Fatalf("over the count quota: %v", err)
	}
	if count, total, err := s.ResourceMapUsage(ctx, p.ID); err != nil || count != 2 || total != 100 {
		t.Fatalf("usage %d %d %v", count, total, err)
	}
	if blobs, err := s.ExpireResourceMaps(ctx, time.Now().Add(-time.Minute), 100); err != nil || len(blobs) != 0 {
		t.Fatalf("expired a map newer than the cutoff: %v %v", blobs, err)
	}
	blobs, err := s.ExpireResourceMaps(ctx, time.Now().Add(time.Minute), 100)
	if err != nil || len(blobs) != 1 || blobs[0] != recorded.BlobID {
		t.Fatalf("expired %v %v, want [%s]", blobs, err, recorded.BlobID)
	}
	if _, err := s.ResourceMap(ctx, p.ID, recorded.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("recorded map after retention: %v", err)
	}
	if _, err := s.ResourceMap(ctx, p.ID, uploaded.ID); err != nil {
		t.Fatalf("uploaded map after retention: %v", err)
	}
}

// A session whose crash report is trimmed stops pointing at it.
func TestCrashTrimClearsSession(t *testing.T) {
	s, p := observeProject(t)
	ctx := t.Context()
	var ids []string
	for range 2 {
		r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddCrashReport(ctx, p.ID, r.ID, store.CrashReport{CrashContext: contract.CrashContext{Kind: "renderer"}}, 1); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	first, err := s.Lookup(ctx, ids[0])
	if err != nil || first.CrashReportID != "" {
		t.Fatalf("session with a trimmed report: crashReportId %q, %v", first.CrashReportID, err)
	}
	if second, err := s.Lookup(ctx, ids[1]); err != nil || second.CrashReportID == "" {
		t.Fatalf("newest report: %q %v", second.CrashReportID, err)
	}
}
