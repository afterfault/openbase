// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func TestTabOwners(t *testing.T) {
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
	other, _, err := s.Admit(ctx, store.CreateParams{ProjectID: p.ID, Region: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	set := func(t *testing.T, tr store.TabTransfer) (*store.TabOwner, bool, error) {
		t.Helper()
		_, cur, changed, err := s.SetTabOwner(ctx, r.ID, &tr, nil)
		return cur, changed, err
	}
	empty := ""

	t.Run("no owners", func(t *testing.T) {
		if list, err := s.TabOwners(ctx, r.ID); err != nil || len(list) != 0 {
			t.Fatalf("%v %v", list, err)
		}
	})

	t.Run("compare and set: exactly one of many racers wins", func(t *testing.T) {
		var wins, lost atomic.Int32
		var wg sync.WaitGroup
		for i := range 32 {
			wg.Go(func() {
				_, _, err := set(t, store.TabTransfer{PageID: "P1", Owner: fmt.Sprintf("agent:r%d", i), Expect: &empty, Via: "api"})
				switch {
				case err == nil:
					wins.Add(1)
				case errors.Is(err, store.ErrTabOwnerChanged):
					lost.Add(1)
				default:
					t.Error(err)
				}
			})
		}
		wg.Wait()
		log, err := s.TabOwnerLog(ctx, r.ID, 100)
		if wins.Load() != 1 || lost.Load() != 31 || err != nil || len(log) != 1 {
			t.Fatalf("wins %d lost %d log %v %v", wins.Load(), lost.Load(), log, err)
		}
	})

	t.Run("allow runs under the lock and can mark a transfer forced", func(t *testing.T) {
		var seen *store.TabOwner
		tr := store.TabTransfer{PageID: "P1", Owner: "agent:b", By: "b", Via: "mcp"}
		_, cur, changed, err := s.SetTabOwner(ctx, r.ID, &tr, func(cur *store.TabOwner, t *store.TabTransfer) error {
			seen = cur
			t.Forced = true
			return nil
		})
		if err != nil || !changed || cur.Owner != "agent:b" || seen == nil || seen.Owner == "agent:b" {
			t.Fatalf("%+v %v %v seen %+v", cur, changed, err, seen)
		}
		refuse := errors.New("no")
		tr = store.TabTransfer{PageID: "P1", Owner: "agent:c", Via: "mcp"}
		if _, cur, _, err := s.SetTabOwner(ctx, r.ID, &tr, func(*store.TabOwner, *store.TabTransfer) error { return refuse }); !errors.Is(err, refuse) || cur.Owner != "agent:b" {
			t.Fatalf("refused transfer: %+v %v", cur, err)
		}
		log, _ := s.TabOwnerLog(ctx, r.ID, 100)
		if len(log) != 2 || !log[len(log)-1].Forced && !log[0].Forced {
			t.Fatalf("log %+v", log)
		}
		// The same owner again changes nothing and logs nothing.
		if _, changed, err := set(t, store.TabTransfer{PageID: "P1", Owner: "agent:b", Via: "api"}); err != nil || changed {
			t.Fatalf("no-op transfer: %v %v", changed, err)
		}
		if log2, _ := s.TabOwnerLog(ctx, r.ID, 100); len(log2) != 2 {
			t.Fatalf("no-op logged: %+v", log2)
		}
	})

	t.Run("prune releases closed tabs and logs them", func(t *testing.T) {
		if _, _, err := set(t, store.TabTransfer{PageID: "P2", Owner: "human", Private: false, Via: "live"}); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := s.SetTabOwner(ctx, other.ID, &store.TabTransfer{PageID: "P2", Owner: "human", Via: "live"}, nil); err != nil {
			t.Fatal(err)
		}
		// The owners as a listing reads them before it takes the open tabs.
		seen, err := s.TabOwners(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		// Between that read and the prune, P1 changes hands and P3 opens and
		// is claimed: neither may be released by this listing.
		if _, _, err := set(t, store.TabTransfer{PageID: "P1", Owner: "agent:c", Via: "api"}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := set(t, store.TabTransfer{PageID: "P3", Owner: "agent:x", Via: "mcp"}); err != nil {
			t.Fatal(err)
		}
		gone, err := s.PruneTabOwners(ctx, r.ID, seen, []string{"P2"})
		if err != nil || len(gone) != 0 {
			t.Fatalf("a stale listing pruned %+v %v", gone, err)
		}
		if l, _ := s.TabOwners(ctx, r.ID); len(l) != 3 {
			t.Fatalf("after a stale listing: %+v", l)
		}
		// A listing taken after both: they are closed now.
		seen, _ = s.TabOwners(ctx, r.ID)
		gone, err = s.PruneTabOwners(ctx, r.ID, seen, []string{"P2"})
		if err != nil || len(gone) != 2 || gone[0].PageID != "P1" || gone[1].PageID != "P3" {
			t.Fatalf("pruned %+v %v", gone, err)
		}
		list, _ := s.TabOwners(ctx, r.ID)
		if len(list) != 1 || list[0].PageID != "P2" {
			t.Fatalf("left %+v", list)
		}
		log, _ := s.TabOwnerLog(ctx, r.ID, 100)
		for _, c := range log[len(log)-2:] {
			if c.Via != "closed" || (c.PageID != "P1" && c.PageID != "P3") || c.Owner != "" {
				t.Fatalf("log %+v", log)
			}
		}
		// Another session's owners are its own.
		if l, _ := s.TabOwners(ctx, other.ID); len(l) != 1 {
			t.Fatalf("other session %+v", l)
		}
	})

	t.Run("the database refuses bad owners and ids", func(t *testing.T) {
		for _, tr := range []store.TabTransfer{
			{PageID: "P3", Owner: "robot", Via: "api"},
			{PageID: "P3", Owner: "agent:", Via: "api"},
			{PageID: "bad id!", Owner: "human", Via: "api"},
			{PageID: "P3", Owner: "human", Via: "elsewhere"},
		} {
			if _, _, err := set(t, tr); err == nil {
				t.Errorf("stored %+v", tr)
			}
		}
		if _, _, _, err := s.SetTabOwner(ctx, "00000000-0000-0000-0000-000000000000", &store.TabTransfer{PageID: "P1", Owner: "human", Via: "api"}, nil); err == nil {
			t.Error("owner set for a session that does not exist")
		}
	})

	t.Run("annotations keep the newest", func(t *testing.T) {
		for i := range store.AnnotationsKept + 5 {
			if _, err := s.AddAnnotation(ctx, r.ID, store.Annotation{PageID: "P2", By: "Ana", Data: json.RawMessage(fmt.Sprintf(`{"n":%d}`, i))}); err != nil {
				t.Fatal(err)
			}
		}
		list, err := s.Annotations(ctx, r.ID, 0, 1000)
		if err != nil || len(list) != store.AnnotationsKept {
			t.Fatalf("%d annotations %v", len(list), err)
		}
		latest, _ := s.LatestAnnotation(ctx, r.ID)
		if list[len(list)-1].ID != latest {
			t.Fatalf("latest %d, list ends at %d", latest, list[len(list)-1].ID)
		}
		after, _ := s.Annotations(ctx, r.ID, latest-2, 10)
		if len(after) != 2 {
			t.Fatalf("after: %d", len(after))
		}
	})

	t.Run("expiry removes them", func(t *testing.T) {
		for _, sess := range []string{r.ID, other.ID} {
			if _, err := s.Finish(ctx, sess, store.Completed, "", ""); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := s.Expire(ctx, time.Now().Add(time.Hour), 10); err != nil {
			t.Fatal(err)
		}
		for _, sess := range []string{r.ID, other.ID} {
			l, _ := s.TabOwners(ctx, sess)
			log, _ := s.TabOwnerLog(ctx, sess, 10)
			a, _ := s.Annotations(ctx, sess, 0, 10)
			if len(l)+len(log)+len(a) != 0 {
				t.Fatalf("after expiry: %d owners, %d log rows, %d annotations", len(l), len(log), len(a))
			}
		}
	})
}
