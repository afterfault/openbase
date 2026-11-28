// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
)

// leaseTable is store.Lease in memory: a holder renews its own lease, anyone
// takes an expired one. stalled holders' calls hang until their deadline,
// like a Postgres that stops answering one replica.
type leaseTable struct {
	mu      sync.Mutex
	holder  string
	expires time.Time
	stalled sync.Map
}

func (l *leaseTable) lease(ctx context.Context, _, holder string, ttl time.Duration) (bool, error) {
	if _, ok := l.stalled.Load(holder); ok {
		<-ctx.Done()
		return false, ctx.Err()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.holder != holder && now.Before(l.expires) {
		return false, nil
	}
	l.holder, l.expires = holder, now.Add(ttl)
	return true, nil
}

func leaderReplica(t *testing.T, name string, table *leaseTable, terms *atomic.Int32) *Service {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	s := &Service{ctx: ctx, cancel: cancel, replica: name, logger: slog.New(slog.DiscardHandler),
		cfg: config.Config{Replica: config.Replica{Lease: 600 * time.Millisecond}}, lease: table.lease,
		lead: func(ctx context.Context) {
			terms.Add(1)
			defer terms.Add(-1)
			<-ctx.Done()
		}}
	t.Cleanup(func() { cancel(); s.wg.Wait() })
	go func() {
		for ctx.Err() == nil {
			s.elect()
			time.Sleep(s.tick())
		}
	}()
	return s
}

// TestLeaderStepsDownWhenRenewalsStall: a replica whose lease renewals hang
// or fail must stop leading before another replica can take the lease, so
// two replicas never lead at once.
func TestLeaderStepsDownWhenRenewalsStall(t *testing.T) {
	table := &leaseTable{}
	var terms atomic.Int32 // leader work running, over both replicas
	a := leaderReplica(t, "a", table, &terms)
	deadline := time.Now().Add(5 * time.Second)
	for !a.Leading() {
		if time.Now().After(deadline) {
			t.Fatal("a never led")
		}
		time.Sleep(5 * time.Millisecond)
	}
	b := leaderReplica(t, "b", table, &terms)
	table.stalled.Store("a", true)
	took := false
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		al, bl := a.Leading(), b.Leading()
		if al && bl {
			t.Fatal("two replicas lead at once")
		}
		if n := terms.Load(); n > 1 {
			t.Fatalf("leader work running on %d replicas", n)
		}
		took = took || bl
	}
	if !took || a.Leading() {
		t.Fatalf("after the stall: a leading=%v, b took over=%v", a.Leading(), took)
	}
	// a's renewals recover; b keeps the lease it holds.
	table.stalled.Delete("a")
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if a.Leading() && b.Leading() {
			t.Fatal("two replicas lead at once after recovery")
		}
	}
	if !b.Leading() {
		t.Fatal("b lost the lease it holds")
	}
}
