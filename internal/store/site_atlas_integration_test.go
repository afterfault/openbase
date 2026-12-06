// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/atlas"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func TestSiteAtlas(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	a, err := s.CreateProject(ctx, "a", 2)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s.CreateProject(ctx, "b", 2)
	c, _ := s.CreateProject(ctx, "c", 2)
	const o = "https://shop.test"
	search := atlas.Affordance{Type: "search", Locator: `input[name="q"]`, Page: "/", Confirmed: "observed"}
	w := store.AtlasWrite{Origin: o, Kind: atlas.KindAffordance, Key: "search:input", Data: search, Source: atlas.SourceObserved, SessionID: "s1", Confidence: 0.5}
	if err := s.RecordAtlas(ctx, a, w); err != nil {
		t.Fatal(err)
	}
	list, err := s.SiteAtlas(ctx, a, o, "")
	if err != nil || len(list) != 1 || list[0].Confidence != 0.5 || list[0].Hits != 1 || list[0].Shared || list[0].SessionID != "s1" {
		t.Fatalf("first: %+v %v", list, err)
	}
	if exp := time.Until(list[0].ExpiresAt); exp < 29*24*time.Hour || exp > 31*24*time.Hour {
		t.Fatalf("affordance expiry %s", exp)
	}
	// Seen again: confidence rises a third of the way to 0.95; used beats observed.
	w.Source, w.Confidence = atlas.SourceUsed, 0.5
	if err := s.RecordAtlas(ctx, a, w); err != nil {
		t.Fatal(err)
	}
	e, err := s.AtlasEntryFor(ctx, a, o, atlas.KindAffordance, "search:input")
	if err != nil || e.Hits != 2 || e.Source != "used" || e.Confidence < 0.66 || e.Confidence > 0.67 {
		t.Fatalf("second: %+v %v", e, err)
	}
	w.Source = atlas.SourceObserved
	_ = s.RecordAtlas(ctx, a, w)
	if e, _ = s.AtlasEntryFor(ctx, a, o, atlas.KindAffordance, "search:input"); e.Source != "used" {
		t.Fatalf("observed replaced used: %+v", e)
	}
	// Misses halve it (0.78 after three sightings); below 0.2 it is gone.
	if err := s.MissAtlas(ctx, a, o, atlas.KindAffordance, "search:input"); err != nil {
		t.Fatal(err)
	}
	if e, err = s.AtlasEntryFor(ctx, a, o, atlas.KindAffordance, "search:input"); err != nil || e.Misses != 1 || e.Confidence > 0.4 {
		t.Fatalf("after a miss: %+v %v", e, err)
	}
	_ = s.MissAtlas(ctx, a, o, atlas.KindAffordance, "search:input")
	if _, err = s.AtlasEntryFor(ctx, a, o, atlas.KindAffordance, "search:input"); err == nil {
		t.Fatal("entry survived falling under 0.2")
	}

	// Other projects see nothing until both are in one share group.
	_ = s.RecordAtlas(ctx, a, store.AtlasWrite{Origin: o, Kind: atlas.KindEndpoint, Key: "GET /api/search", Data: atlas.Endpoint{Method: "GET", Path: "/api/search"}, Source: "observed", SessionID: "s1", Confidence: 0.6})
	_ = s.RecordAtlas(ctx, b, store.AtlasWrite{Origin: o, Kind: atlas.KindEndpoint, Key: "GET /api/items/{id}", Data: atlas.Endpoint{Method: "GET", Path: "/api/items/{id}"}, Source: "observed", Confidence: 0.6})
	if list, _ := s.SiteAtlas(ctx, b, o, ""); len(list) != 1 {
		t.Fatalf("b sees a without sharing: %+v", list)
	}
	_ = s.SetSiteAtlasShareGroup(ctx, a, "team")
	if list, _ := s.SiteAtlas(ctx, b, o, ""); len(list) != 1 {
		t.Fatalf("b sees a when only a opted in: %+v", list)
	}
	_ = s.SetSiteAtlasShareGroup(ctx, b, "team")
	_ = s.SetSiteAtlasShareGroup(ctx, c, "other")
	list, _ = s.SiteAtlas(ctx, b, o, atlas.KindEndpoint)
	if len(list) != 2 || list[0].Shared || !list[1].Shared || list[1].SessionID != "" {
		t.Fatalf("b in the group: %+v", list)
	}
	if list, _ := s.SiteAtlas(ctx, c, o, ""); len(list) != 0 {
		t.Fatalf("another group sees team entries: %+v", list)
	}
	if g, _ := s.SiteAtlasShareGroup(ctx, b); g != "team" {
		t.Fatalf("group %q", g)
	}
	origins, err := s.AtlasOrigins(ctx, a)
	if err != nil || len(origins) != 1 || origins[0].Entries["endpoint"] != 1 {
		t.Fatalf("origins %+v %v", origins, err)
	}

	// Skills: registered, re-verified, older versions refused, failures count.
	sk := atlas.Skill{Name: "login", Ref: "c1", Version: 2, Hash: strings.Repeat("0", 64), Params: []string{"email"},
		Program: json.RawMessage(`{"steps":[{"action":"fill","selector":"input[name=email]","value":"{{email}}"}]}`)}
	if err := s.RegisterSiteSkill(ctx, a, o, sk, ""); err != nil {
		t.Fatal(err)
	}
	old := sk
	old.Version = 1
	if err := s.RegisterSiteSkill(ctx, a, o, old, ""); !errors.Is(err, store.ErrOlderSkill) {
		t.Fatalf("older version: %v", err)
	}
	bad := sk
	bad.Program = json.RawMessage(`{"password":"hunter2"}`)
	if err := s.RegisterSiteSkill(ctx, a, o, bad, ""); err == nil {
		t.Fatal("a literal password was stored")
	}
	if err := s.VerifySiteSkill(ctx, a, o, "login", true); err != nil {
		t.Fatal(err)
	}
	if e, _ := s.AtlasEntryFor(ctx, a, o, atlas.KindSkill, "login"); e.Confidence < 0.94 || e.Source != "registered" {
		t.Fatalf("verified skill %+v", e)
	}
	if err := s.VerifySiteSkill(ctx, a, o, "nope", true); err == nil {
		t.Fatal("verified a missing skill")
	}

	// Expiry and forgetting. Every entry is made older than the 1 ms
	// retention first: on a fast host the skill verified just above can
	// still be inside it, survive the expiry and be forgotten below too.
	time.Sleep(20 * time.Millisecond)
	if n, err := s.ExpireSiteAtlas(ctx, time.Millisecond); err != nil || n == 0 {
		t.Fatalf("retention expiry: %d %v", n, err)
	}
	_ = s.RecordAtlas(ctx, a, store.AtlasWrite{Origin: o, Kind: atlas.KindLimit, Key: "429", Data: atlas.Limit{Status: "429"}, Source: "observed", Confidence: 0.6})
	if n, err := s.ForgetAtlas(ctx, a, o, "", ""); err != nil || n != 1 {
		t.Fatalf("forget: %d %v", n, err)
	}
	if _, err := s.ExpireSiteAtlas(ctx, 0); err != nil {
		t.Fatal(err)
	}
}
