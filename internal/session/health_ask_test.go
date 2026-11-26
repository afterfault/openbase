// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"testing"
	"time"
)

func TestNextHealthAsk(t *testing.T) {
	t0 := time.Unix(1000, 0)
	if got := nextHealthAsk(t0, t0.Add(time.Second)); !got.Equal(t0.Add(time.Second)) {
		t.Fatalf("after a held wait: next ask %v later, want at once", got.Sub(t0.Add(time.Second)))
	}
	if got := nextHealthAsk(t0, t0.Add(5*time.Millisecond)); got.Sub(t0.Add(5*time.Millisecond)) != 150*time.Millisecond {
		t.Fatalf("after a quick answer: next ask %v later, want 150ms", got.Sub(t0.Add(5*time.Millisecond)))
	}
}
