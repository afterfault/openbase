// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/runtime"
)

// slowRemovals is a runtime whose removals take a while, and hang for the
// ids in hang until their context ends.
type slowRemovals struct {
	runtime.Runtime
	took    time.Duration
	hang    map[string]bool
	mu      sync.Mutex
	removed []string
}

func (r *slowRemovals) Remove(ctx context.Context, id string) error {
	if r.hang[id] {
		<-ctx.Done()
		return ctx.Err()
	}
	select {
	case <-time.After(r.took):
	case <-ctx.Done():
		return ctx.Err()
	}
	r.mu.Lock()
	r.removed = append(r.removed, id)
	r.mu.Unlock()
	return nil
}

// Twelve removals of 300 ms each, two of them hung, fit in a budget that one
// after another would need three times over: the hung ones time out alone.
func TestRemoveAllInParallel(t *testing.T) {
	rt := &slowRemovals{took: 300 * time.Millisecond, hang: map[string]bool{"c0": true, "c5": true}}
	s := &Service{rt: rt, logger: slog.New(slog.DiscardHandler)}
	var ids []string
	for i := range 14 {
		ids = append(ids, fmt.Sprintf("c%d", i))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	began := time.Now()
	n, err := s.removeAll(ctx, ids, 500*time.Millisecond)
	if n != 2 || err == nil {
		t.Fatalf("%d not removed (%v), want the 2 hung ones", n, err)
	}
	if len(rt.removed) != 12 {
		t.Fatalf("removed %d of 12", len(rt.removed))
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Fatalf("took %s", took)
	}
}
