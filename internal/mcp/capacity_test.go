// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/store"
)

// An MCP agent gets no Retry-After header, only this text: it must say how
// long to wait.
func TestCapacityRefusalSaysHowLongToWait(t *testing.T) {
	for err, want := range map[error]string{
		&store.Busy{Err: store.ErrDeploymentCapacity, RetryAfter: 5 * time.Second, Limit: 20}:        "capacity: all 20 sessions in use, retry in 5 s",
		&store.Busy{Err: store.ErrStartCapacity, RetryAfter: 3 * time.Second, Limit: 4, Starting: 4}: "capacity: 4 starting, retry in 3 s",
		&store.Busy{Err: store.ErrCapacity, RetryAfter: 1500 * time.Millisecond, Limit: 2}:           "project concurrency limit reached (2 sessions), retry in 2 s",
		&store.Busy{Err: store.ErrDeploymentCapacity, RetryAfter: 5 * time.Second}:                   "the server is at its session capacity, retry in 5 s",
		&store.Busy{Err: store.ErrMemoryCapacity, RetryAfter: 5 * time.Second, Starting: 1}:          "capacity: the session host is low on memory, retry in 5 s",
	} {
		if msg := describe(err); !strings.Contains(msg, want) {
			t.Errorf("describe(%v) = %q, want %q", err, msg, want)
		}
	}
}
