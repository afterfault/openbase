// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"errors"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

// TestProjectKeys checks the data key rows: versions are unique, a key
// wrapped by a key-encryption key the project no longer uses is refused, a
// switch must rewrap exactly the versions there are, each project's keys are
// its own, and starting a project's deletion destroys its keys and refuses
// new ones.
func TestProjectKeys(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	a, err := s.CreateProject(ctx, "a", 3)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateProject(ctx, "b", 3)
	if err != nil {
		t.Fatal(err)
	}
	local := store.KeyProvider{Provider: "local", KEKID: "local:1"}
	if p, err := s.KeyProvider(ctx, a); err != nil || p != nil {
		t.Fatalf("a new project's key setting: %+v %v", p, err)
	}
	if _, err := s.AddProjectKey(ctx, store.ProjectKey{ProjectID: a, Version: 1, Wrapped: []byte("w1"), KEKID: "local:1"}, local); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddProjectKey(ctx, store.ProjectKey{ProjectID: a, Version: 1, Wrapped: []byte("again"), KEKID: "local:1"}, local); !errors.Is(err, store.ErrKeysChanged) {
		t.Fatalf("a second version 1: %v", err)
	}
	if _, err := s.AddProjectKey(ctx, store.ProjectKey{ProjectID: a, Version: 2, Wrapped: []byte("w2"), KEKID: "vault:other"}, local); !errors.Is(err, store.ErrKeysChanged) {
		t.Fatalf("a key wrapped by another key-encryption key: %v", err)
	}
	if _, err := s.AddProjectKey(ctx, store.ProjectKey{ProjectID: a, Version: 2, Wrapped: []byte("w2"), KEKID: "local:1"}, local); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddProjectKey(ctx, store.ProjectKey{ProjectID: b, Version: 1, Wrapped: []byte("b1"), KEKID: "local:1"}, local); err != nil {
		t.Fatal(err)
	}

	vault := store.KeyProvider{ProjectID: a, Provider: "vault", KEKID: "vault:k", Address: "https://vault.example", Mount: "transit", KeyName: "k", SealedToken: []byte("sealed")}
	// A switch that misses version 2 would leave it wrapped by the old key.
	if err := s.SwitchKeyProvider(ctx, vault, []store.ProjectKey{{ProjectID: a, Version: 1, Wrapped: []byte("v1")}}); !errors.Is(err, store.ErrKeysChanged) {
		t.Fatalf("a switch missing a version: %v", err)
	}
	if err := s.SwitchKeyProvider(ctx, vault, []store.ProjectKey{{ProjectID: a, Version: 2, Wrapped: []byte("v2")}, {ProjectID: a, Version: 1, Wrapped: []byte("v1")}}); err != nil {
		t.Fatal(err)
	}
	p, err := s.KeyProvider(ctx, a)
	if err != nil || p == nil || p.Provider != "vault" || p.KEKID != "vault:k" || string(p.SealedToken) != "sealed" {
		t.Fatalf("after the switch: %+v %v", p, err)
	}
	ks, err := s.ProjectKeys(ctx, a)
	if err != nil || len(ks) != 2 || string(ks[0].Wrapped) != "v1" || string(ks[1].Wrapped) != "v2" || ks[0].KEKID != "vault:k" || ks[1].KEKID != "vault:k" {
		t.Fatalf("rewrapped keys: %+v %v", ks, err)
	}
	if k, err := s.ProjectKey(ctx, b, 1); err != nil || string(k.Wrapped) != "b1" || k.KEKID != "local:1" {
		t.Fatalf("the other project's key: %+v %v", k, err)
	}

	if _, _, err := s.BeginProjectDeletion(ctx, a, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProjectKey(ctx, a, 1); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("a deleted project's key: %v", err)
	}
	if _, err := s.AddProjectKey(ctx, store.ProjectKey{ProjectID: a, Version: 3, Wrapped: []byte("late"), KEKID: "vault:k"}, local); err == nil {
		t.Fatal("a key was added to a project being deleted")
	}
	if ks, err := s.ProjectKeys(ctx, a); err != nil || len(ks) != 0 {
		t.Fatalf("keys after the deletion started: %+v %v", ks, err)
	}
	if k, err := s.ProjectKey(ctx, b, 1); err != nil || string(k.Wrapped) != "b1" {
		t.Fatalf("the other project's key after the deletion: %+v %v", k, err)
	}
}
