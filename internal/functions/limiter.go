// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package functions

import (
	"context"
	"sync"
)

// limiter caps the builds and invocations running at once on this replica,
// in total and per project, and how many one project may have waiting.
type limiter struct {
	mu                       sync.Mutex
	total, perProject, queue int
	running                  int
	byProject, queued        map[string]int
	wake                     chan struct{} // closed and replaced when a slot frees
}

func newLimiter(total, perProject, queue int) *limiter {
	return &limiter{total: total, perProject: perProject, queue: queue,
		byProject: map[string]int{}, queued: map[string]int{}, wake: make(chan struct{})}
}

// reserve counts a new run as waiting for project, unless the project's
// queue is full.
func (l *limiter) reserve(project string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.queued[project] >= l.queue {
		return false
	}
	l.queued[project]++
	return true
}

// unreserve drops a reservation that will not run.
func (l *limiter) unreserve(project string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dequeue(project)
}

func (l *limiter) dequeue(project string) {
	if l.queued[project]--; l.queued[project] <= 0 {
		delete(l.queued, project)
	}
}

// acquire turns a reservation into a running slot, waiting until one is
// free; on error the reservation is dropped.
func (l *limiter) acquire(ctx context.Context, project string) error {
	for {
		l.mu.Lock()
		if l.running < l.total && l.byProject[project] < l.perProject {
			l.running++
			l.byProject[project]++
			l.dequeue(project)
			l.mu.Unlock()
			return nil
		}
		wake := l.wake
		l.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			l.unreserve(project)
			return ctx.Err()
		}
	}
}

// release frees a running slot.
func (l *limiter) release(project string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.running--
	if l.byProject[project]--; l.byProject[project] <= 0 {
		delete(l.byProject, project)
	}
	close(l.wake)
	l.wake = make(chan struct{})
}
