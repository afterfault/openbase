// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package session

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

// noClients is a gateway with no client connections.
type noClients struct{ http.Handler }

func (noClients) CloseSession(string, contract.DisconnectReason) {}
func (noClients) ActiveConnections(string) int                   { return 0 }

// A replica that fenced itself re-adopts its own sessions even when the
// first adoption after the fence fails: no other replica adopts a live
// replica's sessions, so one left unattached would stay starting for good
// and a create waiting on it would never answer.
func TestReclaimSurvivesAFailedAdoption(t *testing.T) {
	db, _ := storetest.Postgres(t)
	svc := New(t.Context(), config.Config{}, db, &fakeSandboxes{}, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noClients{}
	project, err := db.CreateProject(t.Context(), "fenced", 3)
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := db.Admit(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Owner: svc.replica})
	if err != nil {
		t.Fatal(err)
	}
	svc.mu.Lock()
	svc.armReclaim(time.Now()) // as fence leaves it
	svc.mu.Unlock()

	failed, cancel := context.WithCancel(t.Context())
	cancel()
	svc.adoptTick(failed)
	svc.adoptTick(t.Context())

	got, err := db.Get(t.Context(), project, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Live() {
		t.Fatalf("session still %s with no sandbox after the retry: the reclaim was lost", got.Status)
	}
}

// A failed adoption with no fence before it re-arms reclaim only for
// sessions created before it: a create that commits its admission after
// that (owner = this replica, not attached yet) is not ended as lost by the
// next adoption.
func TestInFlightCreateSurvivesFailedAdoption(t *testing.T) {
	db, _ := storetest.Postgres(t)
	svc := New(t.Context(), config.Config{}, db, &fakeSandboxes{}, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noClients{}
	project, err := db.CreateProject(t.Context(), "inflight", 3)
	if err != nil {
		t.Fatal(err)
	}
	failed, cancel := context.WithCancel(t.Context())
	cancel()
	svc.adoptTick(failed)
	time.Sleep(10 * time.Millisecond)
	// Create: db.Admit has committed, s.attach has not run yet.
	r, _, err := db.Admit(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Owner: svc.replica})
	if err != nil {
		t.Fatal(err)
	}
	svc.adoptTick(t.Context())
	got, err := db.Get(t.Context(), project, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Live() {
		t.Fatalf("in-flight create ended by the next adoption: %s %s %q", got.Status, got.FailureReason, got.FailureDetail)
	}
}

// A fence between a create's admission and its attach does not end that
// create: adoption skips creates in flight, and reclaims the session at a
// later adoption if its create never attached it.
func TestFenceSparesACreateInFlight(t *testing.T) {
	db, _ := storetest.Postgres(t)
	svc := New(t.Context(), config.Config{}, db, &fakeSandboxes{}, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noClients{}
	project, err := db.CreateProject(t.Context(), "admitting", 3)
	if err != nil {
		t.Fatal(err)
	}
	done := svc.admitting()
	r, _, err := db.Admit(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Owner: svc.replica})
	if err != nil {
		t.Fatal(err)
	}
	svc.mu.Lock()
	svc.armReclaim(time.Now()) // as fence leaves it
	svc.mu.Unlock()
	svc.adoptTick(t.Context())
	got, err := db.Get(t.Context(), project, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Live() {
		t.Fatalf("create in flight ended by the fence's reclaim: %s %s %q", got.Status, got.FailureReason, got.FailureDetail)
	}
	// The create gave up without attaching: the deferred reclaim ends it.
	done()
	svc.adoptTick(t.Context())
	if got, err = db.Get(t.Context(), project, r.ID); err != nil {
		t.Fatal(err)
	}
	if got.Live() {
		t.Fatalf("session still %s after its create gave up: the deferred reclaim was lost", got.Status)
	}
}

// slowList answers List only after a delay, as a busy Docker daemon does.
type slowList struct {
	*fakeSandboxes
	delay time.Duration
}

func (s slowList) List(ctx context.Context) ([]runtime.Instance, error) {
	select {
	case <-time.After(s.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return s.fakeSandboxes.List(ctx)
}

// A runtime slower to list its sandboxes than half the replica lease (the
// heartbeat's own deadline) still lets a replica adopt a dead replica's
// sessions: adoption has its own budget, beside the heartbeat.
func TestAdoptionOutlastsASlowRuntime(t *testing.T) {
	db, _ := storetest.Postgres(t)
	cfg := config.Config{}
	cfg.Replica.Lease = time.Second
	svc := New(t.Context(), cfg, db, slowList{&fakeSandboxes{}, 1500 * time.Millisecond}, &fakeBlobs{}, slog.New(slog.DiscardHandler))
	svc.gateway = noClients{}
	project, err := db.CreateProject(t.Context(), "slow-runtime", 3)
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := db.Admit(t.Context(), store.CreateParams{ProjectID: project, Region: "us-west-2", Owner: "replica-gone"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.register(t.Context()); err != nil {
		t.Fatal(err)
	}
	svc.wg.Go(svc.heartbeat)
	svc.wg.Go(svc.adopter)
	defer svc.Close()
	deadline := time.Now().Add(15 * time.Second)
	for {
		got, err := db.Get(t.Context(), project, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Live() {
			return // adopted, found without a sandbox, and ended as lost
		}
		if time.Now().After(deadline) {
			t.Fatalf("session of a dead replica still %s (owner %v) 15 s on: adoption never finished", got.Status, got.Owner)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
