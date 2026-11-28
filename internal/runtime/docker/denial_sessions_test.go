// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"context"
	"errors"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/runtime"
)

// A pooled sandbox's denials are dropped until a claim gives it a session,
// and the claim is seen: the pooled answer is not remembered.
func TestDenialSessionsPooledThenClaimed(t *testing.T) {
	inspected := map[string]int{}
	state := map[string]runtime.Instance{
		"warm":  {ID: "warm", Pool: "default", WarmID: "w1"},
		"other": {ID: "other"},
	}
	c := &denialSessions{known: map[string]string{}, inspect: func(_ context.Context, id string) (runtime.Instance, error) {
		inspected[id]++
		switch id {
		case "gone":
			return runtime.Instance{}, contract.ErrNotFound
		case "flaky":
			return runtime.Instance{}, errors.New("daemon busy")
		}
		return state[id], nil
	}}
	ctx := context.Background()
	if sid, ok := c.session(ctx, "warm"); !ok || sid != "" {
		t.Fatalf("pooled: %q %v", sid, ok)
	}
	state["warm"] = runtime.Instance{ID: "warm", SessionID: "sess-1"}
	for range 2 {
		if sid, ok := c.session(ctx, "warm"); !ok || sid != "sess-1" {
			t.Fatalf("claimed: %q %v", sid, ok)
		}
	}
	if inspected["warm"] != 2 {
		t.Fatalf("inspected the claimed sandbox %d times, want 2 (then remembered)", inspected["warm"])
	}
	// Containers that are not sandboxes, and gone ones, are remembered as "".
	for _, id := range []string{"other", "other", "gone", "gone"} {
		if sid, ok := c.session(ctx, id); !ok || sid != "" {
			t.Fatalf("%s: %q %v", id, sid, ok)
		}
	}
	if inspected["other"] != 1 || inspected["gone"] != 1 {
		t.Fatalf("inspections: %v", inspected)
	}
	// An inspection error says nothing: the next record asks again.
	for range 2 {
		if _, ok := c.session(ctx, "flaky"); ok {
			t.Fatal("an inspection error was taken as an answer")
		}
	}
	if inspected["flaky"] != 2 {
		t.Fatalf("flaky inspected %d times", inspected["flaky"])
	}
}
