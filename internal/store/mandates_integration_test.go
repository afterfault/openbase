// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
	"github.com/jackc/pgx/v5"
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
	created := now.Add(-time.Minute)
	// hold stores a pending record for an action: only a pending action is
	// charged.
	hold := func(id, status string) {
		t.Helper()
		if _, _, err := s.PutSafeAction(ctx, r.ID, contract.Action{ID: id, SessionID: r.ID, Status: status, Method: "POST", URL: "https://shop.example/pay",
			Host: "shop.example", RequestDigest: digest, CreatedAt: created, UpdatedAt: created}, nil, 10000); err != nil {
			t.Fatal(err)
		}
	}
	next := func() string {
		action++
		id := fmt.Sprintf("act_%012x", action)
		hold(id, contract.ActionPending)
		return id
	}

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

// TestMandateChargeAttacks attacks the charge where it moves money: one
// action raced against two mandates, charges racing refunds at the caps,
// a charge after the action ended, an amount past int64, and a mandate ID
// replayed in another project.
func TestMandateChargeAttacks(t *testing.T) {
	s, dsn := storetest.Postgres(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.Background()) }()
	project := func() store.Project {
		key, _ := auth.NewAPIKey()
		if err := s.Bootstrap(ctx, auth.Digest(key), 4); err != nil {
			t.Fatal(err)
		}
		p, err := s.Authenticate(ctx, auth.Digest(key))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := project()
	r, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	signer := "AkXIZFzonb59ZmGwyKgi3H3BwMi6amevqdKQiLZhdtc"
	if _, err := s.AddMandateSigner(ctx, store.MandateSigner{ProjectID: p.ID, KeyID: signer, PublicKey: make([]byte, 32)}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	n := 0
	add := func(maxMinor, per int64, count int) store.Mandate {
		t.Helper()
		n++
		m, err := s.AddMandate(ctx, store.Mandate{ID: fmt.Sprintf("mdt_%032x", n), ProjectID: p.ID, Signer: signer, Envelope: []byte(`{}`), Currency: "USD",
			MaxMinor: maxMinor, PerMinor: per, MaxCount: count, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	digest := "sha256:" + fmt.Sprintf("%064x", 2)
	action := 0
	created := now.Add(-time.Minute)
	put := func(id, status string) {
		t.Helper()
		if _, _, err := s.PutSafeAction(ctx, r.ID, contract.Action{ID: id, SessionID: r.ID, Status: status, Method: "POST", URL: "https://shop.example/pay",
			Host: "shop.example", RequestDigest: digest, CreatedAt: created, UpdatedAt: created.Add(time.Second)}, nil, 10000); err != nil {
			t.Fatal(err)
		}
	}
	next := func() string {
		action++
		id := fmt.Sprintf("act_%012x", action)
		put(id, contract.ActionPending)
		return id
	}
	// ledger checks that the stored spend and count are the charge rows'.
	ledger := func(m store.Mandate) store.Mandate {
		t.Helper()
		got, err := s.Mandate(ctx, p.ID, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		var sum int64
		var rows int
		if err := db.QueryRow(ctx, "SELECT coalesce(sum(amount_minor),0), count(*) FROM mandate_charges WHERE mandate_id=$1", m.ID).Scan(&sum, &rows); err != nil {
			t.Fatal(err)
		}
		if got.SpentMinor != sum || got.Uses != rows || got.SpentMinor > got.MaxMinor || got.Uses > got.MaxCount {
			t.Fatalf("ledger of %s: spent %d uses %d, charge rows %d of %d", m.ID, got.SpentMinor, got.Uses, rows, sum)
		}
		return got
	}

	t.Run("one action raced against two mandates is charged once", func(t *testing.T) {
		a, b := add(10000, 5000, 10), add(10000, 5000, 10)
		for range 20 {
			id := next()
			var wg sync.WaitGroup
			var mu sync.Mutex
			charged := 0
			for i := range 16 {
				m := a
				if i%2 == 1 {
					m = b
				}
				wg.Go(func() {
					_, ok, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, id, 100, "USD", digest, now)
					if err != nil && !errors.Is(err, store.ErrMandateRefused) {
						t.Error(err)
					}
					if ok {
						mu.Lock()
						charged++
						mu.Unlock()
					}
				})
			}
			wg.Wait()
			if charged != 1 {
				t.Fatalf("%s charged %d times", id, charged)
			}
		}
		if ga, gb := ledger(a), ledger(b); ga.SpentMinor+gb.SpentMinor != 2000 || ga.Uses+gb.Uses != 20 {
			t.Fatalf("two mandates spent %d and %d for 20 payments of 1.00", ga.SpentMinor, gb.SpentMinor)
		}
	})

	t.Run("charges racing refunds never pass the caps", func(t *testing.T) {
		m := add(1000, 300, 4)
		ids := make([]string, 60)
		for i := range ids {
			ids[i] = next()
		}
		var wg sync.WaitGroup
		for i, id := range ids {
			wg.Go(func() {
				amount := int64(100 + 50*(i%5)) // 1.00 to 3.00
				_, ok, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, id, amount, "USD", digest, now)
				if err != nil && !errors.Is(err, store.ErrMandateRefused) {
					t.Error(err)
				}
				if ok && i%3 == 0 {
					if _, err := s.RefundMandate(ctx, r.ID, id); err != nil {
						t.Error(err)
					}
				}
			})
		}
		wg.Wait()
		got := ledger(m)
		if got.Uses == 0 {
			t.Fatal("nothing was charged")
		}
	})

	t.Run("an ended action is not charged", func(t *testing.T) {
		m := add(10000, 5000, 10)
		for _, status := range []string{contract.ActionRejected, contract.ActionGone, contract.ActionApproved} {
			id := next()
			put(id, status)
			if _, _, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, id, 100, "USD", digest, now); !errors.Is(err, store.ErrMandateRefused) {
				t.Fatalf("%s action: %v", status, err)
			}
		}
		// An action never reported is not charged either.
		if _, _, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, "act_ffffffffffff", 100, "USD", digest, now); !errors.Is(err, store.ErrMandateRefused) {
			t.Fatalf("unknown action: %v", err)
		}
		// The end and the charge race: either the charge comes first, and
		// the refund the end's report makes takes it back, or the charge
		// is refused. Never a charge left on an ended action.
		for range 30 {
			id := next()
			var wg sync.WaitGroup
			wg.Go(func() {
				_, _, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, id, 100, "USD", digest, now)
				if err != nil && !errors.Is(err, store.ErrMandateRefused) {
					t.Error(err)
				}
			})
			wg.Go(func() {
				put(id, contract.ActionRejected)
				if _, err := s.RefundMandate(ctx, r.ID, id); err != nil {
					t.Error(err)
				}
			})
			wg.Wait()
			if _, err := s.MandateCharge(ctx, r.ID, id); !errors.Is(err, contract.ErrNotFound) {
				t.Fatalf("an ended action keeps a charge: %v", err)
			}
		}
		if got := ledger(m); got.Uses != 0 {
			t.Fatalf("ended actions spent %d", got.SpentMinor)
		}
	})

	t.Run("amounts past the bounds are refused", func(t *testing.T) {
		m := add(10000, 5000, 10)
		if _, _, err := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, next(), 4000, "USD", digest, now); err != nil {
			t.Fatal(err)
		}
		for _, amount := range []int64{-1, -9223372036854775808, 9223372036854775807, 6001} {
			if _, ok, _ := s.ChargeMandate(ctx, p.ID, m.ID, r.ID, next(), amount, "USD", digest, now); ok {
				t.Fatalf("amount %d charged", amount)
			}
		}
		if got := ledger(m); got.SpentMinor != 4000 || got.Uses != 1 {
			t.Fatalf("after refused amounts: %+v", got)
		}
	})

	t.Run("a mandate ID is registered once, in one project", func(t *testing.T) {
		m := add(100, 100, 1)
		qid, err := s.CreateProject(ctx, "other", 4)
		if err != nil {
			t.Fatal(err)
		}
		q := store.Project{ID: qid}
		if _, err := s.AddMandateSigner(ctx, store.MandateSigner{ProjectID: q.ID, KeyID: signer, PublicKey: make([]byte, 32)}); err != nil {
			t.Fatal(err)
		}
		_, err = s.AddMandate(ctx, store.Mandate{ID: m.ID, ProjectID: q.ID, Signer: signer, Envelope: []byte(`{}`), Currency: "USD",
			MaxMinor: 100, PerMinor: 100, MaxCount: 1, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)})
		if !errors.Is(err, store.ErrMandateExists) {
			t.Fatalf("replayed in another project: %v", err)
		}
		if _, _, err := s.ChargeMandate(ctx, q.ID, m.ID, r.ID, next(), 100, "USD", digest, now); !errors.Is(err, store.ErrMandateRefused) {
			t.Fatalf("charged from another project: %v", err)
		}
	})
}
