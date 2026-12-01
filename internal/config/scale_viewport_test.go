// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

// A warm pool that names no viewport serves sessions created without one,
// so it opens at the same default window.
func TestWarmPoolDefaultViewport(t *testing.T) {
	pools, err := ParsePools("fast:size=1;wide:viewport=1920x1080", "")
	if err != nil || len(pools) != 2 {
		t.Fatalf("pools %+v: %v", pools, err)
	}
	if pools[0].Viewport != (contract.Viewport{Width: 1280, Height: 800}) || pools[0].Viewport != contract.DefaultViewport {
		t.Errorf("default pool viewport %+v", pools[0].Viewport)
	}
	if pools[1].Viewport != (contract.Viewport{Width: 1920, Height: 1080}) {
		t.Errorf("wide pool viewport %+v", pools[1].Viewport)
	}
}
