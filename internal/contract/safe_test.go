// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import "testing"

func TestWarmBypassSafeActions(t *testing.T) {
	launch := SessionConfig{Viewport: Viewport{Width: 1280, Height: 720}}
	cfg := launch
	cfg.SafeActions = &SafeActions{Mode: SafeHold}
	if got := WarmBypass(launch, cfg); got != "safe_actions" {
		t.Fatalf("a safe-action session took a warm browser: %q", got)
	}
}
