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

// A personal context keeps its person's locale and time zone through
// create, read and the list.
func TestPersonalContextFields(t *testing.T) {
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
	name := "mine"
	want := store.ContextOptions{Personal: true, Locale: "de-DE", Timezone: "Europe/Berlin"}
	made, err := s.CreateContext(ctx, p.ID, &name, want)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateContext(ctx, p.ID, nil, store.ContextOptions{}); err != nil {
		t.Fatal(err)
	}
	check := func(where string, c store.Context) {
		t.Helper()
		if c.Personal != want.Personal || c.Locale != want.Locale || c.Timezone != want.Timezone {
			t.Fatalf("%s: personal %v locale %q timezone %q", where, c.Personal, c.Locale, c.Timezone)
		}
	}
	check("create", made)
	got, err := s.Context(ctx, p.ID, made.ID)
	if err != nil {
		t.Fatal(err)
	}
	check("read", got)
	list, err := s.Contexts(ctx, p.ID, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("list has %d contexts, want 2", len(list))
	}
	for _, c := range list {
		if c.ID == made.ID {
			check("list", c.Context)
		} else if c.Personal || c.Locale != "" || c.Timezone != "" {
			t.Fatalf("plain context listed as %+v", c.Context)
		}
	}
}
