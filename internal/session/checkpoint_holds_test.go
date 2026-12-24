// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/safeaction"
	"github.com/afterfault/openbase/internal/store"
)

// holdsAgent is a source's agent with a real safe-action book: it lists the
// capabilities on every answer and seals the book the way the agent does.
type holdsAgent struct {
	book *safeaction.Book
	caps []string
}

func (a *holdsAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(contract.AgentCapabilitiesHeader, strings.Join(a.caps, ","))
	switch {
	case r.URL.Path == contract.AgentPathActions && r.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode(contract.ActionList{Actions: a.book.List(r.URL.Query().Get("status"))})
	case r.URL.Path == contract.AgentPathSeal && r.Method == http.MethodPost:
		var req contract.SealRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch {
		case !req.Sealed:
			a.book.Unseal()
		case req.IfIdle:
			if held := a.book.SealIfIdle(req.By, "checkpointed"); len(held) > 0 {
				wsrelay.HTTPError(w, http.StatusPreconditionFailed, "1 held action(s) await a decision: "+held[0].ID)
				return
			}
		default:
			a.book.Seal(req.By, "checkpointed")
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

type noRelease struct{ failed atomic.Int32 }

func (n *noRelease) Continue() error { return nil }
func (n *noRelease) Fail() error     { n.failed.Add(1); return nil }

func holdsBook(t *testing.T) *safeaction.Book {
	t.Helper()
	c, err := safeaction.Normalize(&contract.SafeActions{Mode: "hold", TimeoutMS: 60000})
	if err != nil {
		t.Fatal(err)
	}
	p, err := safeaction.Compile(c)
	if err != nil {
		t.Fatal(err)
	}
	return safeaction.NewBook(p, time.Now, func(contract.ActionReport) {})
}

func hold(b *safeaction.Book) (contract.Action, *noRelease) {
	r := &noRelease{}
	return b.Hold(contract.Action{SessionID: "src", Method: "POST", URL: "https://shop.test/pay", Host: "shop.test"}, safeaction.Hold, "S1", r), r
}

// A live fork must not reject what its source waits on: a source holding
// a request refuses the fork and keeps the request pending, an idle source
// forks and holds again afterwards, and an agent that cannot seal only when
// idle is not asked to seal at all.
func TestLiveForkKeepsTheSourcesHeldRequests(t *testing.T) {
	cp := &fakeLiveCheckpointer{fakeCheckpointer: fakeCheckpointer{policy: "pol"}}
	s, db := liveService(cp)
	agent := &holdsAgent{book: holdsBook(t), caps: contract.AgentCapabilities}
	srv := httptest.NewServer(agent)
	defer srv.Close()
	l := runningSession(s, db, "src")
	r := db.sessions["src"]
	r.AgentURL, r.Observe.SafeActions = srv.URL, &contract.SafeActions{Mode: "hold"}
	db.sessions["src"] = r
	var creates atomic.Int32
	s.fork.create = func(_ context.Context, p store.CreateParams) (store.Session, error) {
		creates.Add(1)
		return store.Session{ID: p.ID, Status: store.Running}, nil
	}

	pending, rel := hold(agent.book)
	_, err := s.ForkLive(context.Background(), "p1", "src", 2, store.CreateParams{ProjectID: "p1"}, ForkOptions{})
	if !errors.Is(err, ErrCheckpointBusy) || !errors.Is(err, ErrHoldsPending) || !strings.Contains(err.Error(), pending.ID) {
		t.Fatalf("live fork of a source with a held request: %v", err)
	}
	if got, _ := agent.book.Get(pending.ID); got.Status != contract.ActionPending || rel.failed.Load() != 0 {
		t.Fatalf("the source's held request after the refused fork: %+v (failed %d)", got, rel.failed.Load())
	}
	if cp.snaps.Load() != 0 || creates.Load() != 0 || len(db.saved) != 0 || l.checkpointing || l.release {
		t.Fatalf("refused fork: snapshots %d, forks %d, checkpoints %d, checkpointing %v, release %v",
			cp.snaps.Load(), creates.Load(), len(db.saved), l.checkpointing, l.release)
	}
	// The source can still decide it, as if nothing had happened.
	if _, err := agent.book.Decide(pending.ID, contract.ActionDecision{Decision: "approve", By: "api"}); err != nil {
		t.Fatalf("decide after the refused fork: %v", err)
	}

	started, err := s.ForkLive(context.Background(), "p1", "src", 2, store.CreateParams{ProjectID: "p1"}, ForkOptions{})
	if err != nil || len(started) != 2 || cp.snaps.Load() != 1 {
		t.Fatalf("live fork of an idle source: %d started, %d snapshots, %v", len(started), cp.snaps.Load(), err)
	}
	if later, _ := hold(agent.book); later.Status != contract.ActionPending {
		t.Fatalf("a hold on the source after the fork: %+v", later)
	}

	// An agent that ignores IfIdle would reject the pending request: it is
	// refused before any seal.
	agent.caps = []string{contract.AgentCapabilityExit}
	_, err = s.ForkLive(context.Background(), "p1", "src", 1, store.CreateParams{ProjectID: "p1"}, ForkOptions{})
	if !errors.Is(err, runtime.ErrUnsupported) || cp.snaps.Load() != 1 {
		t.Fatalf("live fork on an agent without %s: %v (snapshots %d)", contract.AgentCapabilitySealIfIdle, err, cp.snaps.Load())
	}
	if n := len(agent.book.List(contract.ActionPending)); n != 1 {
		t.Fatalf("%d pending after the refused fork, want the 1 held after the fork", n)
	}
}

// A live checkpoint's files are on the replica that took it: another
// replica refuses its fork clearly and deletes only the record.
func TestLiveCheckpointForkedOnAnotherReplica(t *testing.T) {
	cp := &fakeLiveCheckpointer{fakeCheckpointer: fakeCheckpointer{policy: "pol"}}
	s, db := liveService(cp)
	s.replica = "replica-a"
	runningSession(s, db, "src")
	c, err := s.Checkpoint(context.Background(), "p1", "src")
	if err != nil {
		t.Fatal(err)
	}
	s.fork.create = func(context.Context, store.CreateParams) (store.Session, error) {
		t.Fatal("a fork started on a replica without the checkpoint's files")
		return store.Session{}, nil
	}
	s.replica = "replica-b"
	if _, err := s.Fork(context.Background(), "p1", c.ID, 1, store.CreateParams{ProjectID: "p1"}); !errors.Is(err, ErrCheckpointElsewhere) {
		t.Fatalf("fork on another replica: %v", err)
	}
	if err := s.DeleteCheckpoint(context.Background(), "p1", c.ID); err != nil {
		t.Fatal(err)
	}
	if len(db.saved) != 0 || len(cp.deleted) != 0 {
		t.Fatalf("delete on another replica: %d records left, deleted snapshots %v", len(db.saved), cp.deleted)
	}
}
