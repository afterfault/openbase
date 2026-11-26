// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package store_test

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/store/storetest"
)

func TestAdmissionAndRetention(t *testing.T) {
	s, _ := storetest.Postgres(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, err := auth.NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.Bootstrap(ctx, auth.Digest(key), 1); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.Authenticate(ctx, auth.Digest(key))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Authenticate(ctx, auth.Digest("wrong")); !errors.Is(err, contract.ErrUnauthorized) {
		t.Fatalf("wrong key: %v", err)
	}
	in := store.CreateParams{ProjectID: p.ID, Region: "us-west-2", LogSession: true, IdempotencyKey: "retry"}
	var wg sync.WaitGroup
	type result struct {
		s     store.Session
		fresh bool
		err   error
	}
	results := make(chan result, 12)
	for range cap(results) {
		wg.Go(func() { v, f, e := s.Admit(ctx, in); results <- result{v, f, e} })
	}
	wg.Wait()
	close(results)
	var id string
	var fresh int
	for v := range results {
		if v.err != nil {
			t.Fatal(v.err)
		}
		if id != "" && id != v.s.ID {
			t.Fatal("retry admitted another session")
		}
		id = v.s.ID
		if v.fresh {
			fresh++
		}
	}
	if fresh != 1 {
		t.Fatalf("created %d", fresh)
	}
	in.IdempotencyKey = ""
	if _, _, err := s.Admit(ctx, in); !errors.Is(err, store.ErrCapacity) {
		t.Fatalf("concurrency: %v", err)
	}
	if _, err := s.Get(ctx, "another project", id); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("wrong project: %v", err)
	}
	r, err := s.Ready(ctx, id, "http://agent")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finish(ctx, id, store.Completed, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finish(ctx, id, store.Failed, contract.FailureRuntime, "unexpected exit"); !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("changed final status: %v", err)
	}
	in.IdempotencyKey = "retry"
	replay, f, err := s.Admit(ctx, in)
	if err != nil || f || replay.Original().UpdatedAt != r.UpdatedAt {
		t.Fatalf("create snapshot after release: %v", err)
	}
	entries := make([]json.RawMessage, store.LogLimit+1)
	for i := range entries {
		entries[i] = json.RawMessage(`{"method":"latest"}`)
	}
	entries[0] = json.RawMessage(`{"method":"oldest"}`)
	if err := s.AppendLogs(ctx, id, entries, 2); err != nil {
		t.Fatal(err)
	}
	logs, err := s.Logs(ctx, p.ID, id)
	if err != nil || len(logs) != store.LogLimit {
		t.Fatalf("retention: %d, %v", len(logs), err)
	}
	var first map[string]string
	if err := json.Unmarshal(logs[0], &first); err != nil || first["method"] != "latest" {
		t.Fatal("oldest entry retained")
	}
}
