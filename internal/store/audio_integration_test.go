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

// browserSettings.audio persists with the session, and audio_record's WAV
// files are a kind of artifact the table accepts.
func TestSessionAudioPersist(t *testing.T) {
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
	on, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2", Audio: true})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Lookup(ctx, on.ID); err != nil || !got.Audio {
		t.Fatalf("audio did not persist: %v %v", got.Audio, err)
	}
	off, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Lookup(ctx, off.ID); err != nil || got.Audio {
		t.Fatalf("audio must be off by default: %v %v", got.Audio, err)
	}
	if _, err := s.CreateArtifact(ctx, store.Artifact{ID: "speaker-1", ProjectID: p.ID, SessionID: on.ID, Kind: "audio", Name: "speaker.wav", ContentType: "audio/wav", Size: 44}); err != nil {
		t.Fatalf("audio artifact: %v", err)
	}
}
