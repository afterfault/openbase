// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"testing"
)

// A create that leaves start slots to others (a waiting live fork) is
// refused that many slots earlier; the live-session cap is unchanged.
func TestStartReserve(t *testing.T) {
	for _, c := range []struct {
		maxStarting, reserve, starting int
		busy                           bool
	}{
		{3, 0, 2, false}, {3, 0, 3, true},
		{3, 1, 1, false}, {3, 1, 2, true},
		{1, 1, 0, true}, // a cap of one slot leaves forks nothing while others wait
		{0, 1, 50, false},
		{3, -4, 3, true}, // a negative reserve is no reserve
	} {
		err := deploymentBusy(CreateParams{MaxStarting: c.maxStarting, StartReserve: c.reserve}, c.starting, c.starting)
		if busy := errors.Is(err, ErrStartCapacity); busy != c.busy {
			t.Errorf("cap %d, reserve %d, %d starting: busy %v, want %v", c.maxStarting, c.reserve, c.starting, busy, c.busy)
		}
		var b *Busy
		if errors.As(err, &b) && b.Limit != c.maxStarting {
			t.Errorf("refusal reports limit %d, want the cap %d", b.Limit, c.maxStarting)
		}
	}
	if err := deploymentBusy(CreateParams{MaxSessions: 4, MaxStarting: 3, StartReserve: 1}, 0, 4); !errors.Is(err, ErrDeploymentCapacity) || errors.Is(err, ErrStartCapacity) {
		t.Fatalf("live cap: %v", err)
	}
}
