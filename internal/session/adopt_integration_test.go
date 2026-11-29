// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package session

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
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
	svc.reclaim = true // as fence leaves it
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
