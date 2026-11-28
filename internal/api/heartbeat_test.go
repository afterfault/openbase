// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// A sandbox whose session just ended keeps its heartbeat answered while the
// owner saves its state; only after endGrace (or for an unknown session)
// is it told to stop.
func TestHeartbeatStatusDuringEnd(t *testing.T) {
	now := time.Now()
	at := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	for _, c := range []struct {
		rec  store.Session
		err  error
		want string
	}{
		{store.Session{Status: store.Running}, nil, "live"},
		{store.Session{Status: store.Pending}, nil, "live"},
		{store.Session{Status: store.Completed, EndedAt: at(0)}, nil, "ending"},
		{store.Session{Status: store.Completed, EndedAt: at(2*time.Minute + 30*time.Second)}, nil, "ending"},
		{store.Session{Status: store.Completed, EndedAt: at(endGrace + time.Second)}, nil, "ended"},
		{store.Session{Status: store.Completed}, nil, "ended"},
		{store.Session{}, contract.ErrNotFound, "ended"},
	} {
		if got := heartbeatStatus(c.rec, c.err, now); got != c.want {
			t.Errorf("%+v %v: %q, want %q", c.rec.Status, c.err, got, c.want)
		}
	}
}
