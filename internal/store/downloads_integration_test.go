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

func TestDownloadUsageAndSoftwareWebGL(t *testing.T) {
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
	on, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2", SoftwareWebGL: true})
	if err != nil || !on.SoftwareWebGL {
		t.Fatalf("softwareWebGL on: %+v %v", on.SoftwareWebGL, err)
	}
	off, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Lookup(ctx, off.ID); err != nil || got.SoftwareWebGL {
		t.Fatalf("softwareWebGL off did not persist: %v %v", got.SoftwareWebGL, err)
	}
	if n, size, err := s.DownloadUsage(ctx, on.ID, ""); err != nil || n != 0 || size != 0 {
		t.Fatalf("empty usage %d %d %v", n, size, err)
	}
	for i, d := range []store.Download{{Filename: "a.csv", Size: 10, BlobID: "b1"}, {Filename: "b.csv", Size: 32, BlobID: "b2"}, {Filename: "a.csv", Size: 5, BlobID: "b3"}} {
		d.MimeType, d.Checksum = "text/csv", "x"
		if _, err := s.PutDownload(ctx, on.ID, d); err != nil {
			t.Fatalf("put %d: %v", i, err)
		}
	}
	if _, err := s.PutDownload(ctx, off.ID, store.Download{Filename: "c.csv", MimeType: "text/csv", Size: 99, Checksum: "x", BlobID: "b4"}); err != nil {
		t.Fatal(err)
	}
	if n, size, err := s.DownloadUsage(ctx, on.ID, ""); err != nil || n != 2 || size != 37 {
		t.Fatalf("usage %d files %d bytes %v; want 2 files 37 bytes (a replaced copy counts once)", n, size, err)
	}
	if n, size, err := s.DownloadUsage(ctx, on.ID, "a.csv"); err != nil || n != 1 || size != 32 {
		t.Fatalf("usage except a.csv %d %d %v", n, size, err)
	}
}
