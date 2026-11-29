// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func TestActivityEvents(t *testing.T) {
	s, dsn := storetest.Postgres(t)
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
	other, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	status := func(id, st string) {
		t.Helper()
		if _, err := admin.Exec(ctx, "UPDATE sessions SET status=$2, expires_at=now()+interval '30 seconds' WHERE id=$1", id, st); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("concurrent appends get one gapless sequence", func(t *testing.T) {
		var wg sync.WaitGroup
		for i := range 40 {
			wg.Go(func() {
				if _, err := s.AppendEvent(ctx, r.ID, "pointer", json.RawMessage(fmt.Sprintf(`{"n":%d}`, i))); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		list, err := s.Events(ctx, r.ID, 0, 100)
		if err != nil || len(list) != 40 {
			t.Fatalf("%d events, %v", len(list), err)
		}
		for i, e := range list {
			if e.Seq != int64(i+1) || e.V != store.EventVersion || e.SessionID != r.ID || e.Type != "pointer" {
				t.Fatalf("event %d: %+v", i, e)
			}
		}
		// Another session has its own sequence.
		if e, err := s.AppendEvent(ctx, other.ID, "navigation", json.RawMessage(`{}`)); err != nil || e.Seq != 1 {
			t.Fatalf("other session: %+v %v", e, err)
		}
	})

	t.Run("resume after a seq", func(t *testing.T) {
		list, err := s.Events(ctx, r.ID, 10, 5)
		if err != nil || len(list) != 5 || list[0].Seq != 11 || list[4].Seq != 15 {
			t.Fatalf("after 10: %+v %v", list, err)
		}
		if list, _ := s.Events(ctx, r.ID, 40, 5); len(list) != 0 {
			t.Fatal("events after the last")
		}
	})

	t.Run("bad events are refused", func(t *testing.T) {
		if _, err := s.AppendEvent(ctx, r.ID, "Bad Type", json.RawMessage(`{}`)); err == nil {
			t.Fatal("bad type stored")
		}
		if _, err := s.AppendEvent(ctx, r.ID, "pointer", json.RawMessage(`[1]`)); err == nil {
			t.Fatal("non-object data stored")
		}
		if _, err := s.AppendEvent(ctx, "00000000-0000-4000-8000-000000000000", "pointer", json.RawMessage(`{}`)); err == nil {
			t.Fatal("event for a missing session stored")
		}
		// A refused event leaves no gap.
		e, err := s.AppendEvent(ctx, r.ID, "pointer", json.RawMessage(`{}`))
		if err != nil || e.Seq != 41 {
			t.Fatalf("after refusals: %+v %v", e, err)
		}
	})

	t.Run("the buffer is bounded", func(t *testing.T) {
		for range store.EventsKept + 60 {
			if _, err := s.AppendEvent(ctx, r.ID, "pointer", json.RawMessage(`{}`)); err != nil {
				t.Fatal(err)
			}
		}
		list, err := s.Events(ctx, r.ID, 0, 5000)
		if err != nil {
			t.Fatal(err)
		}
		last := list[len(list)-1].Seq
		if len(list) > store.EventsKept+50 || len(list) < store.EventsKept || last != int64(41+store.EventsKept+60) {
			t.Fatalf("kept %d events, last %d", len(list), last)
		}
		for i := 1; i < len(list); i++ {
			if list[i].Seq != list[i-1].Seq+1 {
				t.Fatal("a gap in the kept events")
			}
		}
		st, err := s.EventState(ctx, r.ID)
		if err != nil || st.Seq != last || st.ProjectID != p.ID {
			t.Fatalf("state %+v %v", st, err)
		}
	})

	t.Run("expiring and ended are announced once", func(t *testing.T) {
		if first, _ := s.MarkEnded(ctx, r.ID); first {
			t.Fatal("a pending session announced as ended")
		}
		status(r.ID, store.Running)
		if first, err := s.MarkExpiring(ctx, r.ID); err != nil || !first {
			t.Fatalf("expiring %v %v", first, err)
		}
		if first, _ := s.MarkExpiring(ctx, r.ID); first {
			t.Fatal("expiring announced twice")
		}
		if first, _ := s.MarkEnded(ctx, r.ID); first {
			t.Fatal("a running session announced as ended")
		}
		status(r.ID, store.Completed)
		if first, err := s.MarkEnded(ctx, r.ID); err != nil || !first {
			t.Fatalf("ended %v %v", first, err)
		}
		if first, _ := s.MarkEnded(ctx, r.ID); first {
			t.Fatal("ended announced twice")
		}
	})

	t.Run("control", func(t *testing.T) {
		c, err := s.Control(ctx, other.ID)
		if err != nil || c.Holder != store.HolderAgent {
			t.Fatalf("default %+v %v", c, err)
		}
		prev, cur, changed, err := s.SetControl(ctx, other.ID, store.HolderHuman, "Ana")
		if err != nil || !changed || prev.Holder != store.HolderAgent || cur.Holder != store.HolderHuman || cur.By != "Ana" || cur.Since == nil {
			t.Fatalf("take %+v %+v %v %v", prev, cur, changed, err)
		}
		if _, _, changed, _ := s.SetControl(ctx, other.ID, store.HolderHuman, "Ana"); changed {
			t.Fatal("taking control twice changed it")
		}
		if _, cur, changed, _ := s.SetControl(ctx, other.ID, store.HolderAgent, "api"); !changed || cur.Holder != store.HolderAgent {
			t.Fatal("give back")
		}
		if c, _ := s.Control(ctx, other.ID); c.Holder != store.HolderAgent {
			t.Fatalf("after give back %+v", c)
		}
	})

	t.Run("sign-in moves once", func(t *testing.T) {
		name := "site"
		cx, err := s.CreateContext(ctx, p.ID, &name, store.ContextOptions{})
		if err != nil {
			t.Fatal(err)
		}
		c, err := s.CreateAccountConnect(ctx, store.AccountConnect{ProjectID: p.ID, SessionID: other.ID, ContextID: cx.ID, HandoffID: "h1", URL: "https://site.test/login", CreatedContext: true})
		if err != nil || c.Status != store.ConnectPending {
			t.Fatalf("create %+v %v", c, err)
		}
		if got, err := s.AccountConnectBySession(ctx, other.ID); err != nil || got.ID != c.ID {
			t.Fatalf("by session %+v %v", got, err)
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		wins := 0
		for range 8 {
			wg.Go(func() {
				_, ok, err := s.MoveAccountConnect(ctx, c.ID, store.ConnectPending, store.ConnectSaving, "", []string{"site.test"})
				if err != nil {
					t.Error(err)
				}
				if ok {
					mu.Lock()
					wins++
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		if wins != 1 {
			t.Fatalf("%d concurrent moves won", wins)
		}
		if ok, _ := s.IsAccount(ctx, p.ID, cx.ID); ok {
			t.Fatal("an unsaved sign-in counts as an account")
		}
		if _, ok, _ := s.MoveAccountConnect(ctx, c.ID, store.ConnectSaving, store.ConnectConnected, "", nil); !ok {
			t.Fatal("connect")
		}
		list, err := s.Accounts(ctx, p.ID)
		if err != nil || len(list) != 1 || list[0].ContextID != cx.ID || len(list[0].Domains) != 1 || list[0].Domains[0] != "site.test" {
			t.Fatalf("accounts %+v %v", list, err)
		}
		if ok, _ := s.IsAccount(ctx, p.ID, cx.ID); !ok {
			t.Fatal("a connected sign-in is not an account")
		}
		if err := s.ForgetAccount(ctx, p.ID, cx.ID); err != nil {
			t.Fatal(err)
		}
		if list, _ := s.Accounts(ctx, p.ID); len(list) != 0 {
			t.Fatalf("forgotten account listed: %+v", list)
		}
	})

	t.Run("a context whose profile cannot be removed is kept", func(t *testing.T) {
		cx, err := s.CreateContext(ctx, p.ID, nil, store.ContextOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := admin.Exec(ctx, "UPDATE contexts SET blob_id='profile-x', journal_blob_id='journal-x' WHERE id=$1", cx.ID); err != nil {
			t.Fatal(err)
		}
		gone := errors.New("blob store down")
		err = s.DeleteContextRemoving(ctx, p.ID, cx.ID, func(context.Context, []string) error { return gone })
		if !errors.Is(err, gone) {
			t.Fatalf("failed removal returned %v", err)
		}
		var blob string
		var deleted bool
		if err := admin.QueryRow(ctx, "SELECT coalesce(blob_id,''),deleted FROM contexts WHERE id=$1", cx.ID).Scan(&blob, &deleted); err != nil || deleted || blob != "profile-x" {
			t.Fatalf("after a failed removal: blob %q deleted %v err %v", blob, deleted, err)
		}
		var removed []string
		if err := s.DeleteContextRemoving(ctx, p.ID, cx.ID, func(_ context.Context, b []string) error { removed = b; return nil }); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(removed) != "[journal-x profile-x]" {
			t.Fatalf("removed %v", removed)
		}
		if _, err := s.Context(ctx, p.ID, cx.ID); err == nil {
			t.Fatal("a deleted context is still found")
		}
	})
}
