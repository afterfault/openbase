// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package exit

import (
	"context"
	"sync"
	"time"
)

// bucket is a token bucket shared by every stream of one exit: rate bytes
// per second, bursting up to one second's worth. A zero rate never waits.
type bucket struct {
	mu     sync.Mutex
	rate   float64
	tokens float64
	last   time.Time
}

func newBucket(rate int64) *bucket {
	b := &bucket{}
	b.set(rate)
	return b
}

// set changes the rate; the bucket starts full.
func (b *bucket) set(rate int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rate, b.tokens, b.last = float64(max(rate, 0)), float64(max(rate, 0)), time.Now()
}

// wait takes n bytes from the bucket, sleeping while it is empty.
func (b *bucket) wait(ctx context.Context, n int) error {
	for n > 0 {
		b.mu.Lock()
		if b.rate <= 0 {
			b.mu.Unlock()
			return nil
		}
		now := time.Now()
		b.tokens = min(b.rate, b.tokens+now.Sub(b.last).Seconds()*b.rate)
		b.last = now
		take := min(float64(n), b.rate)
		if b.tokens >= take {
			b.tokens -= take
			n -= int(take)
			b.mu.Unlock()
			continue
		}
		need := time.Duration((take - b.tokens) / b.rate * float64(time.Second))
		b.mu.Unlock()
		t := time.NewTimer(max(need, time.Millisecond))
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}
