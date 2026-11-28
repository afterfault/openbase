// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"crypto/ed25519"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/botauth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func botAuthKey(t *testing.T, project string) store.BotAuthKey {
	t.Helper()
	priv, id, err := botauth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return store.BotAuthKey{ID: id, ProjectID: project, PublicKey: priv.Public().(ed25519.PublicKey), SealedSeed: []byte("sealed")}
}

func TestBotAuthKeysAndSettings(t *testing.T) {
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
	if v, err := s.BotAuthSettings(ctx, p.ID); v != nil || err != nil {
		t.Fatalf("settings before any: %+v %v", v, err)
	}
	if err := s.DeleteBotAuthSettings(ctx, p.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("delete missing settings: %v", err)
	}
	v, err := s.SetBotAuthSettings(ctx, p.ID, store.BotAuthSettings{SignatureAgent: "https://a.test/x", Format: "cloudflare", Hosts: []string{"a.test"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBotAuthSettings(ctx, p.ID, store.BotAuthSettings{SignatureAgent: "https://b.test/x", Format: "ietf", All: true}); err != nil {
		t.Fatal(err)
	}
	got, err := s.BotAuthSettings(ctx, p.ID)
	if err != nil || got == nil || got.SignatureAgent != "https://b.test/x" || got.Format != "ietf" || !got.All || len(got.Hosts) != 0 || !got.CreatedAt.Equal(v.CreatedAt) {
		t.Fatalf("settings read back %+v %v", got, err)
	}
	if _, err := s.SetBotAuthSettings(ctx, p.ID, store.BotAuthSettings{SignatureAgent: "https://b.test/x", Format: "other"}); err == nil {
		t.Fatal("an unknown format was stored")
	}
	if _, err := s.SetBotAuthSettings(ctx, p.ID, store.BotAuthSettings{SignatureAgent: "https://b.test/x", Format: "ietf", All: true, Hosts: []string{"a.test"}}); err == nil {
		t.Fatal("all and hosts were stored together")
	}

	// Keys: the limit counts published keys only, under concurrency too.
	const limit = 3
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Go(func() { _, errs[i] = s.AddBotAuthKey(ctx, botAuthKey(t, p.ID), 0, 0, limit) })
	}
	wg.Wait()
	ok, refused := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, store.ErrBotAuthKeyLimit):
			refused++
		default:
			t.Fatal(err)
		}
	}
	if ok != limit || refused != len(errs)-limit {
		t.Fatalf("%d added, %d refused; want %d added", ok, refused, limit)
	}
	keys, err := s.BotAuthKeys(ctx, p.ID)
	if err != nil || len(keys) != limit {
		t.Fatalf("keys %d %v", len(keys), err)
	}
	now := time.Now()
	for _, k := range keys {
		if k.Status(now.Add(time.Second)) != store.BotAuthActive || string(k.SealedSeed) != "sealed" || len(k.PublicKey) != 32 {
			t.Fatalf("key %+v", k)
		}
	}
	revoked, err := s.RevokeBotAuthKey(ctx, p.ID, keys[0].ID)
	if err != nil || revoked.RevokedAt == nil || revoked.Status(time.Now()) != store.BotAuthRevoked {
		t.Fatalf("revoke %+v %v", revoked, err)
	}
	again, err := s.RevokeBotAuthKey(ctx, p.ID, keys[0].ID)
	if err != nil || !again.RevokedAt.Equal(*revoked.RevokedAt) {
		t.Fatalf("revoking twice moved the time: %+v %v", again, err)
	}
	if _, err := s.RevokeBotAuthKey(ctx, p.ID, "missing"); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("revoke missing: %v", err)
	}
	other := botAuthKey(t, "nope")
	if _, err := s.RevokeBotAuthKey(ctx, "nope", keys[1].ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("another project revoked a key: %v", err)
	}
	if _, err := s.AddBotAuthKey(ctx, other, 0, 0, limit); err == nil {
		t.Fatal("a key was stored for a missing project")
	}

	// Rotation: the new key activates after the delay; the others retire
	// overlap after that, and only the revoked one is untouched.
	fresh, retiring, err := s.RotateBotAuthKey(ctx, botAuthKey(t, p.ID), time.Hour, 2*time.Hour, limit+1)
	if err != nil {
		t.Fatal(err)
	}
	if len(retiring) != limit-1 {
		t.Fatalf("%d keys retiring, want %d", len(retiring), limit-1)
	}
	for _, k := range retiring {
		if k.RetiresAt == nil || k.RetiresAt.Sub(fresh.ActivatesAt) != 2*time.Hour {
			t.Fatalf("retiring key %+v, new key activates %v", k, fresh.ActivatesAt)
		}
	}
	if d := fresh.ActivatesAt.Sub(fresh.CreatedAt); d < time.Hour-time.Second || d > time.Hour+time.Second {
		t.Fatalf("activation delay %v", d)
	}
	keys, _ = s.BotAuthKeys(ctx, p.ID)
	now = time.Now()
	if fresh.Status(now) != store.BotAuthPending || !fresh.Published(now) || fresh.Usable(now) {
		t.Fatalf("new key %s", fresh.Status(now))
	}
	if k, ok := store.SigningKey(keys, "", now); !ok || k.ID == fresh.ID || k.Status(now) != store.BotAuthRetiring {
		t.Fatalf("signing key before activation %+v %v", k, ok)
	}
	later := fresh.ActivatesAt.Add(time.Minute)
	if k, ok := store.SigningKey(keys, "", later); !ok || k.ID != fresh.ID {
		t.Fatalf("signing key after activation %+v %v", k, ok)
	}
	if k, ok := store.SigningKey(keys, retiring[0].ID, later); !ok || k.ID != retiring[0].ID {
		t.Fatalf("pinned retiring key %+v %v", k, ok)
	}
	gone := fresh.ActivatesAt.Add(3 * time.Hour)
	if _, ok := store.SigningKey(keys, retiring[0].ID, gone); ok {
		t.Fatal("a retired key still signs when pinned")
	}
	if _, ok := store.SigningKey(keys, keys[len(keys)-1].ID, now); ok && keys[len(keys)-1].RevokedAt != nil {
		t.Fatal("a revoked key signs when pinned")
	}
	// A second rotation keeps the earlier, sooner retirement.
	if _, again, err := s.RotateBotAuthKey(ctx, botAuthKey(t, p.ID), 10*time.Hour, 10*time.Hour, limit+2); err != nil {
		t.Fatal(err)
	} else {
		for _, k := range again {
			for _, r := range retiring {
				if k.ID == r.ID && !k.RetiresAt.Equal(*r.RetiresAt) {
					t.Fatalf("rotation pushed a retirement later: %v to %v", r.RetiresAt, k.RetiresAt)
				}
			}
		}
	}

	// A session keeps its options; one without them stores none.
	opts := &store.BotAuthOptions{SignatureAgent: "https://b.test/x", Format: "ietf", Hosts: []string{"a.test", "*.b.test"}, KeyID: fresh.ID}
	r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2", BotAuth: opts})
	if err != nil {
		t.Fatal(err)
	}
	back, err := s.Lookup(ctx, r.ID)
	if err != nil || back.BotAuth == nil || back.BotAuth.KeyID != fresh.ID || len(back.BotAuth.Hosts) != 2 || back.BotAuth.Format != "ietf" {
		t.Fatalf("session options %+v %v", back.BotAuth, err)
	}
	plain, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	if plain.BotAuth != nil {
		t.Fatalf("session without bot auth has %+v", plain.BotAuth)
	}
}
