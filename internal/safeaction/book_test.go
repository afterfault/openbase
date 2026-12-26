// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package safeaction

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

type fakeRelease struct {
	sent, failed atomic.Int32
	err          error
}

func (f *fakeRelease) Continue() error { f.sent.Add(1); return f.err }
func (f *fakeRelease) Fail() error     { f.failed.Add(1); return f.err }

func book(t *testing.T, c contract.SafeActions) (*Book, *[]contract.ActionReport) {
	t.Helper()
	n, err := Normalize(&c)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Compile(n)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var reports []contract.ActionReport
	return NewBook(p, time.Now, func(r contract.ActionReport) { mu.Lock(); reports = append(reports, r); mu.Unlock() }), &reports
}

func post() contract.Action {
	return contract.Action{Method: "POST", URL: "https://shop.test/checkout", Host: "shop.test"}
}

func TestBookOneDecision(t *testing.T) {
	b, reports := book(t, contract.SafeActions{Mode: "hold", TimeoutMS: 60000})
	r := &fakeRelease{}
	a := b.Hold(post(), Hold, "S1", r)
	if a.Status != contract.ActionPending || a.ExpiresAt == nil || len(a.ID) != 16 {
		t.Fatalf("held %+v", a)
	}
	var wg sync.WaitGroup
	var won atomic.Int32
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := "approve"
			if i%2 == 1 {
				d = "reject"
			}
			if _, err := b.Decide(a.ID, contract.ActionDecision{Decision: d, By: "api"}); err == nil {
				won.Add(1)
			} else if !errors.Is(err, ErrDecided) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if won.Load() != 1 || r.sent.Load()+r.failed.Load() != 1 {
		t.Fatalf("decisions %d, released %d+%d", won.Load(), r.sent.Load(), r.failed.Load())
	}
	b.Detach("S1")
	b.Reset()
	if r.sent.Load()+r.failed.Load() != 1 {
		t.Fatal("a decided request was released again")
	}
	if _, err := b.Decide("act_000000000000", contract.ActionDecision{Decision: "approve"}); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
	if len(*reports) != 2 {
		t.Fatalf("reports %d, want held and decided", len(*reports))
	}
}

// SealIfIdle checks and seals in one step: with a request pending it seals
// nothing and leaves the request decidable; idle, it seals, and holds that
// race it are either pending before (and refuse it) or refused after.
func TestBookSealIfIdle(t *testing.T) {
	b, _ := book(t, contract.SafeActions{Mode: "hold", TimeoutMS: 60000})
	r := &fakeRelease{}
	a := b.Hold(post(), Hold, "S1", r)
	if held := b.SealIfIdle(SealCheckpoint, "checkpointed"); len(held) != 1 || held[0].ID != a.ID {
		t.Fatalf("seal with a pending request: %+v", held)
	}
	if got, _ := b.Get(a.ID); got.Status != contract.ActionPending || r.failed.Load() != 0 {
		t.Fatalf("pending request after the refused seal: %+v", got)
	}
	if next := b.Hold(post(), Hold, "S1", &fakeRelease{}); next.Status != contract.ActionPending {
		t.Fatalf("the refused seal sealed the book: %+v", next)
	}
	b.Reset()
	if held := b.SealIfIdle(SealCheckpoint, "checkpointed"); held != nil {
		t.Fatalf("idle seal refused: %+v", held)
	}
	if late := b.Hold(post(), Hold, "S1", &fakeRelease{}); late.Status != contract.ActionRejected {
		t.Fatalf("a hold after the seal: %+v", late)
	}
	if !b.Unseal() {
		t.Fatal("unseal of a checkpoint seal")
	}
	if after := b.Hold(post(), Hold, "S1", &fakeRelease{}); after.Status != contract.ActionPending {
		t.Fatalf("a hold after the unseal: %+v", after)
	}

	// Race holds against the seal: whatever the order, no request that was
	// pending is rejected by it.
	for range 200 {
		b, _ := book(t, contract.SafeActions{Mode: "hold", TimeoutMS: 60000})
		done := make(chan contract.Action)
		go func() { done <- b.Hold(post(), Hold, "S1", &fakeRelease{}) }()
		held := b.SealIfIdle(SealCheckpoint, "checkpointed")
		h := <-done
		switch {
		case len(held) == 1 && h.Status == contract.ActionPending:
		case held == nil && h.Status == contract.ActionRejected:
		default:
			t.Fatalf("seal reported %d pending, the hold is %s", len(held), h.Status)
		}
		if got, _ := b.Get(h.ID); h.Status == contract.ActionPending && got.Status != contract.ActionPending {
			t.Fatalf("a hold pending before the seal became %s", got.Status)
		}
	}
}

func TestBookTimeoutBlockAndLimits(t *testing.T) {
	b, _ := book(t, contract.SafeActions{Mode: "hold", TimeoutMS: 1000})
	r := &fakeRelease{}
	a := b.Hold(post(), Hold, "S1", r)
	ch := b.Changed()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("no timeout")
	}
	if got := b.List(contract.ActionRejected); len(got) != 1 || got[0].ID != a.ID || got[0].DecidedBy != "timeout" || r.failed.Load() != 1 {
		t.Fatalf("after timeout %+v", got)
	}
	blocked := &fakeRelease{}
	if a := b.Hold(post(), Block, "S1", blocked); a.Status != contract.ActionBlocked || blocked.failed.Load() != 1 {
		t.Fatalf("block %+v", a)
	}
	for range MaxPending {
		b.Hold(post(), Hold, "S2", &fakeRelease{})
	}
	over := &fakeRelease{}
	if a := b.Hold(post(), Hold, "S2", over); a.Status != contract.ActionRejected || over.failed.Load() != 1 {
		t.Fatalf("past MaxPending %+v", a)
	}
	b.Detach("S2")
	if n := len(b.List(contract.ActionGone)); n != MaxPending {
		t.Fatalf("gone %d", n)
	}
	// Approve sends; a release error is recorded as gone.
	sent := &fakeRelease{err: errors.New("closed")}
	a = b.Hold(post(), Hold, "S3", sent)
	if rec, err := b.Decide(a.ID, contract.ActionDecision{Decision: "approve", By: "api"}); err != nil || rec.Outcome != "gone" || sent.sent.Load() != 1 {
		t.Fatalf("approve %+v %v", rec, err)
	}
	b.RejectAll("fork", "x")
	if len(b.List(contract.ActionPending)) != 0 {
		t.Fatal("pending after RejectAll")
	}
}

func TestBookOnTimeoutApprove(t *testing.T) {
	b, _ := book(t, contract.SafeActions{Mode: "hold", TimeoutMS: 1000, OnTimeout: "approve"})
	r := &fakeRelease{}
	b.Hold(post(), Hold, "S1", r)
	deadline := time.Now().Add(3 * time.Second)
	for r.sent.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := b.List(contract.ActionApproved); len(got) != 1 || got[0].DecidedBy != "timeout" {
		t.Fatalf("%+v", got)
	}
}

func TestHoldRecordsOnTimeout(t *testing.T) {
	for on, want := range map[string]string{"": "reject", "reject": "reject", "approve": "approve"} {
		b, _ := book(t, contract.SafeActions{Mode: "hold", OnTimeout: on})
		rec := b.Hold(post(), Hold, "s", &fakeRelease{})
		if rec.OnTimeout != want {
			t.Errorf("onTimeout %q: record says %q", on, rec.OnTimeout)
		}
	}
}

func TestBookComplete(t *testing.T) {
	b, reports := book(t, contract.SafeActions{Mode: "hold", TimeoutMS: 60000})
	rec := post()
	rec.RequestDigest, rec.RequestSalt = "sha256:00", make([]byte, 32)
	a := b.Hold(rec, Hold, "S1", &fakeRelease{})
	done := contract.ActionCompletion{At: time.Now(), Status: 200, ResponseDigest: "sha256:11"}
	if b.Complete(a.ID, done) {
		t.Fatal("completed a pending action")
	}
	if _, err := b.Decide(a.ID, contract.ActionDecision{Decision: "approve", By: "api"}); err != nil {
		t.Fatal(err)
	}
	if !b.Complete(a.ID, done) || b.Complete(a.ID, done) {
		t.Fatal("an approved action must complete exactly once")
	}
	if b.Complete("act_000000000000", done) {
		t.Fatal("completed an unknown action")
	}
	last := (*reports)[len(*reports)-1]
	if last.Action.Completion == nil || last.Action.Completion.Status != 200 || len(last.RequestSalt) != 32 || last.Action.RequestDigest != "sha256:00" {
		t.Fatalf("completion report %+v", last)
	}
	for _, r := range *reports {
		if len(r.RequestSalt) != 32 {
			t.Fatalf("a report without the salt: %+v", r)
		}
	}
	r := b.Hold(post(), Hold, "S1", &fakeRelease{})
	if _, err := b.Decide(r.ID, contract.ActionDecision{Decision: "reject", By: "api"}); err != nil {
		t.Fatal(err)
	}
	if b.Complete(r.ID, done) {
		t.Fatal("completed a rejected action")
	}
}

// A held record says its page details are still to come until they are in,
// and one refused at once never does.
func TestBookDescribing(t *testing.T) {
	b, reports := book(t, contract.SafeActions{Mode: "hold", TimeoutMS: 60000})
	rec := post()
	rec.Describing = true
	a := b.Hold(rec, Hold, "S1", &fakeRelease{})
	if !a.Describing {
		t.Fatalf("held %+v", a)
	}
	b.Describe(a.ID, "", "", "", nil)
	if got := b.List(contract.ActionPending); len(got) != 1 || got[0].Describing {
		t.Fatalf("described %+v", got)
	}
	if blocked := b.Hold(rec, Block, "S1", &fakeRelease{}); blocked.Describing {
		t.Fatalf("blocked %+v", blocked)
	}
	_ = reports
}
