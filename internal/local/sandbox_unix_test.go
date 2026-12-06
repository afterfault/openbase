// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package local

import (
	"context"
	"testing"
)

// The one start lacksSandbox makes ends by itself on a real browser that
// can start, and says nothing about a sandbox then.
func TestLacksSandboxOfAWorkingBrowser(t *testing.T) {
	restrictUserNS(t)
	if lacksSandbox(context.Background(), testChrome(t)) {
		t.Fatal("a browser that starts: lacksSandbox said yes")
	}
}
