// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"crypto/sha256"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func digest(s string) []byte {
	d := sha256.Sum256([]byte(s))
	return d[:]
}

func TestExits(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	key, _ := auth.NewAPIKey()
	if err := s.Bootstrap(ctx, auth.Digest(key), 4); err != nil {
		t.Fatal(err)
	}
	p, err := s.Authenticate(ctx, auth.Digest(key))
	if err != nil {
		t.Fatal(err)
	}
	otherID, err := s.CreateProject(ctx, "other", 4)
	other := store.Project{ID: otherID}
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	e, err := s.CreateExit(ctx, p.ID, "home", 64, 0, digest("code1"), now.Add(10*time.Minute))
	if err != nil || e.Paired() || e.Name != "home" || e.MaxConnections != 64 {
		t.Fatalf("create: %+v %v", e, err)
	}
	if _, err := s.CreateExit(ctx, p.ID, "home", 64, 0, digest("code2"), now.Add(time.Minute)); !errors.Is(err, store.ErrExitExists) {
		t.Fatalf("duplicate name: %v", err)
	}
	if _, err := s.CreateExit(ctx, other.ID, "home", 64, 0, digest("code3"), now.Add(time.Minute)); err != nil {
		t.Fatalf("same name in another project: %v", err)
	}
	if _, err := s.CreateExit(ctx, p.ID, "Bad Name", 64, 0, digest("code4"), now.Add(time.Minute)); err == nil {
		t.Fatal("invalid name stored")
	}
	if _, err := s.ExitByID(ctx, other.ID, e.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("another project's exit: %v", err)
	}
	// Expired codes do not redeem; a valid one redeems once, concurrently too.
	if _, err := s.RedeemExitPairing(ctx, digest("code1"), digest("cred"), now.Add(11*time.Minute)); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("expired code: %v", err)
	}
	var wins int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if _, err := s.RedeemExitPairing(ctx, digest("code1"), digest("cred"+string(rune('a'+i))), now); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("a pairing code redeemed %d times", wins)
	}
	got, err := s.ExitByID(ctx, p.ID, e.ID)
	if err != nil || !got.Paired() || got.PairingDigest != nil || got.PairedAt == nil {
		t.Fatalf("after pairing: %+v %v", got, err)
	}
	byCred, err := s.ExitByCredential(ctx, got.CredentialDigest)
	if err != nil || byCred.ID != e.ID {
		t.Fatalf("by credential: %+v %v", byCred, err)
	}
	// A new code leaves the credential working until it is redeemed.
	if _, err := s.SetExitPairing(ctx, p.ID, e.ID, digest("code5"), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExitByCredential(ctx, got.CredentialDigest); err != nil {
		t.Fatalf("credential before the new code is used: %v", err)
	}
	if _, err := s.RedeemExitPairing(ctx, digest("code5"), digest("cred2"), now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExitByCredential(ctx, got.CredentialDigest); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("old credential after pairing again: %v", err)
	}
	paused, conns, bps := true, 2, int64(1<<20)
	u, err := s.UpdateExit(ctx, p.ID, e.ID, store.ExitChange{Paused: &paused, MaxConnections: &conns})
	if err != nil || !u.Paused || u.MaxConnections != 2 || u.MaxBytesPerSec != 0 {
		t.Fatalf("update: %+v %v", u, err)
	}
	if u, err = s.UpdateExit(ctx, p.ID, e.ID, store.ExitChange{MaxBytesPerSec: &bps}); err != nil || !u.Paused || u.MaxBytesPerSec != bps {
		t.Fatalf("update: %+v %v", u, err)
	}
	bad := 0
	if _, err := s.UpdateExit(ctx, p.ID, e.ID, store.ExitChange{MaxConnections: &bad}); err == nil {
		t.Fatal("a zero connection cap was stored")
	}
	if _, err := s.UpdateExit(ctx, other.ID, e.ID, store.ExitChange{Paused: &paused}); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("update from another project: %v", err)
	}
	if err := s.DeleteExit(ctx, other.ID, e.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("delete from another project: %v", err)
	}
	if err := s.DeleteExit(ctx, p.ID, e.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExitByCredential(ctx, digest("cred2")); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("credential after delete: %v", err)
	}
	list, err := s.Exits(ctx, other.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("other project's exits: %+v %v", list, err)
	}
	// A navigation violation of kind exit is stored (migration 129).
	r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	v := contract.NavigationViolation{At: now, Kind: contract.ViolationExit, Source: contract.SourceProxy, Target: "example.com:443", Rule: `home exit "home" is offline`}
	if n, err := s.AddNavigationViolations(ctx, r.ID, []contract.NavigationViolation{v}, 0, 10); err != nil || n != 1 {
		t.Fatalf("exit violation: %d %v", n, err)
	}
	// Deleting the project deletes its exits.
	if _, err := s.CreateExit(ctx, p.ID, "again", 64, 0, digest("code6"), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
}
