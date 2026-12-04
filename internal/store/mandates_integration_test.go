// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

// TestMandateCharges charges mandates from many goroutines at once, at
// the caps: the spend and the count never pass the bounds, a replayed
// approval is charged once, and a refused or refunded charge leaves the
// budget as it was.
func TestMandateCharges(t *testing.T) {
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
	r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	signer := "AkXIZFzonb59ZmGwyKgi3H3BwMi6amevqdKQiLZhdtc"
	if _, err := s.AddMandateSigner(ctx, store.MandateSigner{ProjectID: p.ID, KeyID: signer, PublicKey: make([]byte, 32)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddMandateSigner(ctx, store.MandateSigner{ProjectID: p.ID, KeyID: signer, PublicKey: make([]byte, 32)}); !errors.Is(err, store.ErrSignerExists) {
		t.Fatalf("second signer: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	n := 0
	add := func(maxMinor, per int64, count int, signer string) (store.Mandate, error) {
		n++
		return s.AddMandate(ctx, store.Mandate{ID: fmt.Sprintf("mdt_%032x", n), ProjectID: p.ID, Signer: signer, Envelope: []byte(`{}`), Currency: "USD",
			MaxMinor: maxMinor, PerMinor: per, MaxCount: count, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)})
	}
	if _, err := add(100, 100, 1, "BkXIZFzonb59ZmGwyKgi3H3BwMi6amevqdKQiLZhdtc"); !errors.Is(err, store.ErrUnknownSigner) {
		t.Fatalf("unknown signer: %v", err)
	}
	if _, err := s.AddMandate(ctx, store.Mandate{ID: fmt.Sprintf("mdt_%032x", n), ProjectID: p.ID, Signer: signer, Envelope: []byte(`{}`), Currency: "USD",
		MaxMinor: 1, PerMinor: 1, MaxCount: 1, NotBefore: now, NotAfter: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddMandate(ctx, store.Mandate{ID: fmt.Sprintf("mdt_%032x", n), ProjectID: p.ID, Signer: signer, Envelope: []byte(`{}`), Currency: "USD",
		MaxMinor: 1, PerMinor: 1, MaxCount: 1, NotBefore: now, NotAfter: now.Add(time.Hour)}); !errors.Is(err, store.ErrMandateExists) {
		t.Fatalf("registered twice: %v", err)
	}
	digest := "sha256:" + fmt.Sprintf("%064x", 1)
	action := 0
	next := func() string { action++; return fmt.Sprintf("act_%012x", action) }

	// 40 payments of 25.00 race for a 100.00 budget with 5 uses: four win.
	m, err := add(10000, 3000, 5, signer)
	if err != nil {
		t.Fatal(err)
	}
	race := func(m store.Mandate, workers int, amount int64, ids func(i int) string) (won []store.MandateCharge, refused int) {
		var mu sync.Mutex
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range workers {
			id := ids(i)
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				c, charged, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, id, amount, "USD", digest, now)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case errors.Is(err, store.ErrMandateRefused):
					refused++
				case err != nil:
					t.Error(err)
				case charged:
					won = append(won, c)
				}
			}()
		}
		close(start)
		wg.Wait()
		return won, refused
	}
	ids := make([]string, 40)
	for i := range ids {
		ids[i] = next()
	}
	won, refused := race(m, 40, 2500, func(i int) string { return ids[i] })
	got, _ := s.Mandate(ctx, p.ID, m.ID)
	if len(won) != 4 || refused != 36 || got.SpentMinor != 10000 || got.Uses != 4 {
		t.Fatalf("budget race: %d won, %d refused, spent %d, uses %d", len(won), refused, got.SpentMinor, got.Uses)
	}
	befores := map[int64]bool{}
	uses := map[int]bool{}
	for _, c := range won {
		befores[c.SpentBefore], uses[c.Use] = true, true
	}
	if len(befores) != 4 || !befores[0] || !befores[7500] || len(uses) != 4 {
		t.Fatalf("charges overlap: %+v", won)
	}

	// The count is a cap too: 30 payments of 0.01 race for 3 uses.
	m, _ = add(10000, 3000, 3, signer)
	for i := range ids[:30] {
		ids[i] = next()
	}
	if won, _ := race(m, 30, 1, func(i int) string { return ids[i] }); len(won) != 3 {
		t.Fatalf("count race: %d won", len(won))
	}

	// A replayed approval, 20 times at once: one charge.
	m, _ = add(10000, 3000, 5, signer)
	same := next()
	won, _ = race(m, 20, 1000, func(int) string { return same })
	got, _ = s.Mandate(ctx, p.ID, m.ID)
	if len(won) != 1 || got.SpentMinor != 1000 || got.Uses != 1 {
		t.Fatalf("replay: %d charged, spent %d, uses %d", len(won), got.SpentMinor, got.Uses)
	}
	if c, charged, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, same, 1000, "USD", digest, now); err != nil || charged || c.AmountMinor != 1000 {
		t.Fatalf("replay after: %+v %v %v", c, charged, err)
	}

	// Refused: past the per-payment cap, another currency, outside the
	// window, another project, revoked. None of them spends anything.
	for name, charge := range map[string]func() error{
		"per payment": func() error {
			_, _, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, next(), 3001, "USD", digest, now)
			return err
		},
		"currency": func() error {
			_, _, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, next(), 100, "USDC", digest, now)
			return err
		},
		"expired": func() error {
			_, _, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, next(), 100, "USD", digest, now.Add(time.Hour))
			return err
		},
		"not yet": func() error {
			_, _, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, next(), 100, "USD", digest, now.Add(-2*time.Hour))
			return err
		},
		"project": func() error {
			_, _, err := s.ChargeMandate(ctx, "other", m.ID, r.ID, next(), 100, "USD", digest, now)
			return err
		},
		"zero": func() error {
			_, _, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, next(), 0, "USD", digest, now)
			return err
		},
	} {
		if err := charge(); !errors.Is(err, store.ErrMandateRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got, _ := s.Mandate(ctx, p.ID, m.ID); got.SpentMinor != 1000 || got.Uses != 1 {
		t.Fatalf("refusals spent: %+v", got)
	}

	// A refund gives the budget back; a second refund finds nothing.
	if ok, err := s.RefundMandate(ctx, r.ID, same); err != nil || !ok {
		t.Fatalf("refund: %v %v", ok, err)
	}
	if ok, _ := s.RefundMandate(ctx, r.ID, same); ok {
		t.Fatal("refunded twice")
	}
	if got, _ := s.Mandate(ctx, p.ID, m.ID); got.SpentMinor != 0 || got.Uses != 0 {
		t.Fatalf("after refund: %+v", got)
	}

	// Revoked, directly or with its signer: nothing more is charged.
	if _, err := s.RevokeMandate(ctx, p.ID, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, next(), 100, "USD", digest, now); !errors.Is(err, store.ErrMandateRefused) {
		t.Fatalf("revoked: %v", err)
	}
	m, _ = add(10000, 3000, 5, signer)
	if err := s.RevokeMandateSigner(ctx, p.ID, signer); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, next(), 100, "USD", digest, now); !errors.Is(err, store.ErrMandateRefused) {
		t.Fatalf("signer revoked: %v", err)
	}
	if _, err := add(100, 100, 1, signer); !errors.Is(err, store.ErrUnknownSigner) {
		t.Fatalf("revoked signer registered a mandate: %v", err)
	}
}
