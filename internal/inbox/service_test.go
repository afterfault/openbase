// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package inbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

func TestCreateValidatesTTL(t *testing.T) {
	s := newService(Options{Domain: "inbox.test"}, &fakeDB{})
	ctx := context.Background()
	b, err := s.Create(ctx, "p1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(b.ExpiresAt); d < 23*time.Hour || d > 25*time.Hour {
		t.Fatalf("default ttl gave expiry in %v", d)
	}
	local, _, _ := strings.Cut(b.Address, "@")
	if len(local) != 16 || local != strings.ToLower(local) {
		t.Fatalf("local part %q", local)
	}
	if other, _ := s.Create(ctx, "p1", 0); other.Address == b.Address {
		t.Fatal("addresses repeat")
	}
	for _, ttl := range []time.Duration{-time.Second, time.Second, 8 * 24 * time.Hour} {
		if _, err := s.Create(ctx, "p1", ttl); !errors.Is(err, ErrInvalid) {
			t.Fatalf("ttl %v: %v, want ErrInvalid", ttl, err)
		}
	}
}

func TestMessagesLongPollWakesOnDelivery(t *testing.T) {
	s, _, addr := startServer(t, func(s *Service) { s.pollEvery = time.Minute })
	b := mustInbox(t, s, "p1")
	sent := make(chan error, 1)
	go func() {
		time.Sleep(200 * time.Millisecond)
		sent <- send(addr, "x@app.test", []string{b.Address}, verifyMail)
	}()
	start := time.Now()
	list, err := s.Messages(context.Background(), "p1", b.Address, Query{Wait: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); len(list) != 1 || d > 3*time.Second {
		t.Fatalf("got %d messages after %v", len(list), d)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
}

func TestMessagesFiltersAndTimesOut(t *testing.T) {
	s, _, addr := startServer(t, nil)
	b := mustInbox(t, s, "p1")
	ctx := context.Background()
	for _, subj := range []string{"Welcome", "Verify your email", "Reset password"} {
		if err := send(addr, "x@app.test", []string{b.Address}, "Subject: "+subj+"\r\n\r\nx\r\n"); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.Messages(ctx, "p1", b.ID, Query{})
	if err != nil || len(all) != 3 || all[0].Subject != "Welcome" {
		t.Fatalf("all: %v %v", len(all), err)
	}
	got, err := s.Messages(ctx, "p1", b.ID, Query{SubjectContains: "VERIFY"})
	if err != nil || len(got) != 1 || got[0].Subject != "Verify your email" {
		t.Fatalf("subject filter: %+v %v", got, err)
	}
	got, err = s.Messages(ctx, "p1", b.ID, Query{Since: all[0].ReceivedAt, Limit: 1})
	if err != nil || len(got) != 1 || got[0].ID != all[1].ID {
		t.Fatalf("since+limit: %+v %v", got, err)
	}
	start := time.Now()
	got, err = s.Messages(ctx, "p1", b.ID, Query{SubjectContains: "never", Wait: 150 * time.Millisecond})
	if err != nil || len(got) != 0 || time.Since(start) < 150*time.Millisecond {
		t.Fatalf("timeout: %+v %v after %v", got, err, time.Since(start))
	}
	if _, err = s.Messages(ctx, "p2", b.ID, Query{}); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("other project: %v", err)
	}
	if _, err = s.Messages(ctx, "p1", b.ID, Query{Wait: 121 * time.Second}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("wait too long: %v", err)
	}
	c, cancel := context.WithCancel(ctx)
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err = s.Messages(c, "p1", b.ID, Query{SubjectContains: "never", Wait: time.Minute}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	s.waiters.mu.Lock()
	left := len(s.waiters.m)
	s.waiters.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d waiter sets leaked", left)
	}
}

func TestMessagesNewestFirst(t *testing.T) {
	s, _, addr := startServer(t, nil)
	b := mustInbox(t, s, "p1")
	for i := 1; i <= 7; i++ {
		subj := fmt.Sprintf("Mail %d", i)
		if i == 4 {
			subj = "Receipt"
		}
		if err := send(addr, "x@app.test", []string{b.Address}, "Subject: "+subj+"\r\n\r\nx\r\n"); err != nil {
			t.Fatal(err)
		}
	}
	subjects := func(q Query) []string {
		t.Helper()
		list, err := s.Messages(context.Background(), "p1", b.ID, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range list {
			out = append(out, m.Subject)
		}
		return out
	}
	if got := subjects(Query{Newest: true, Limit: 5}); !slices.Equal(got, []string{"Mail 7", "Mail 6", "Mail 5", "Receipt", "Mail 3"}) {
		t.Fatalf("newest 5: %v", got)
	}
	if got := subjects(Query{Newest: true, Limit: 2, SubjectContains: "mail"}); !slices.Equal(got, []string{"Mail 7", "Mail 6"}) {
		t.Fatalf("newest filtered: %v", got)
	}
	if got := subjects(Query{Limit: 2}); !slices.Equal(got, []string{"Mail 1", "Mail 2"}) {
		t.Fatalf("oldest first by default: %v", got)
	}
}

func TestDeliveryPassesCaps(t *testing.T) {
	s, db, addr := startServer(t, nil)
	b := mustInbox(t, s, "p1")
	if err := send(addr, "x@app.test", []string{b.Address}, verifyMail); err != nil {
		t.Fatal(err)
	}
	db.mu.Lock()
	caps := db.caps
	db.mu.Unlock()
	if caps.PerInbox != perInboxMessages || caps.ProjectBytes != projectBytes {
		t.Fatalf("delivery used caps %+v", caps)
	}
}
