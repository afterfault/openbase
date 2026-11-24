//go:build integration

package store_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func TestInboxQueries(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	p1, err := s.CreateProject(ctx, "inbox-a", 1)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := s.CreateProject(ctx, "inbox-b", 1)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateInbox(ctx, p1, "Mixed.Case@Inbox.Test", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if b.Address != "mixed.case@inbox.test" || b.ProjectID != p1 || b.ID == "" {
		t.Fatalf("created %+v", b)
	}
	if _, err := s.CreateInbox(ctx, p2, "MIXED.case@inbox.test", time.Now().Add(time.Hour)); err == nil {
		t.Fatal("duplicate address accepted")
	}
	if got, err := s.InboxByAddress(ctx, "MIXED.CASE@inbox.test"); err != nil || got.ID != b.ID {
		t.Fatalf("by address: %+v %v", got, err)
	}
	for _, key := range []string{b.ID, "Mixed.Case@inbox.test"} {
		if got, err := s.ProjectInbox(ctx, p1, key); err != nil || got.ID != b.ID {
			t.Fatalf("project inbox %q: %+v %v", key, got, err)
		}
		if _, err := s.ProjectInbox(ctx, p2, key); !errors.Is(err, contract.ErrNotFound) {
			t.Fatalf("other project saw inbox via %q: %v", key, err)
		}
	}
	if _, err := s.InboxByAddress(ctx, "unknown@inbox.test"); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}

	first, err := s.AddInboxMessage(ctx, store.InboxMessage{InboxID: b.ID, From: "a@app.test", Subject: "one", Text: "t", HTML: "<p>h</p>", Size: 10})
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == "" || first.ReceivedAt.IsZero() || first.To == nil || first.Links == nil {
		t.Fatalf("first %+v", first)
	}
	second, err := s.AddInboxMessage(ctx, store.InboxMessage{InboxID: b.ID, From: "a@app.test", To: []string{"x@inbox.test"}, Subject: "two",
		Links: []string{"https://app.test/v?a=1&b=2"}, Size: 20})
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.InboxMessages(ctx, b.ID, time.Time{}, 10)
	if err != nil || len(list) != 2 || list[0].ID != first.ID || list[1].ID != second.ID {
		t.Fatalf("list %+v %v", list, err)
	}
	if !slices.Equal(list[1].Links, second.Links) || !slices.Equal(list[1].To, second.To) || list[0].HTML != "<p>h</p>" || list[1].Size != 20 {
		t.Fatalf("round trip %+v", list)
	}
	if list, err = s.InboxMessages(ctx, b.ID, first.ReceivedAt, 10); err != nil || len(list) != 1 || list[0].ID != second.ID {
		t.Fatalf("since %+v %v", list, err)
	}
	if list, err = s.InboxMessages(ctx, b.ID, time.Time{}, 1); err != nil || len(list) != 1 || list[0].ID != first.ID {
		t.Fatalf("limit %+v %v", list, err)
	}

	gone, err := s.CreateInbox(ctx, p1, "gone@inbox.test", time.Now().Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InboxByAddress(ctx, gone.Address); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("expired inbox found by address: %v", err)
	}
	if _, err := s.ProjectInbox(ctx, p1, gone.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("expired inbox found in project: %v", err)
	}
	if _, err := s.AddInboxMessage(ctx, store.InboxMessage{InboxID: gone.ID, Subject: "late"}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ExpireInboxes(ctx, time.Now()); err != nil || n != 1 {
		t.Fatalf("expire: %d %v", n, err)
	}
	if list, err := s.InboxMessages(ctx, gone.ID, time.Time{}, 10); err != nil || len(list) != 0 {
		t.Fatalf("expired inbox kept messages: %+v %v", list, err)
	}
	if n, err := s.ExpireInboxes(ctx, time.Now().Add(2*time.Hour)); err != nil || n != 1 {
		t.Fatalf("expire live inbox later: %d %v", n, err)
	}
}
