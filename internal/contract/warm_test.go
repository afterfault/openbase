// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import "testing"

func TestWarmBypassSoftwareWebGL(t *testing.T) {
	pooled := SessionConfig{Viewport: Viewport{Width: 1024, Height: 768}}
	for _, tc := range []struct {
		name          string
		launch, claim bool // DisableSoftwareWebGL of the pooled browser and of the session
		want          string
	}{
		{"both on", false, false, ""},
		{"both off", true, true, ""},
		{"session off, pool on", false, true, "software_webgl"},
		{"session on, pool off", true, false, "software_webgl"},
	} {
		launch, cfg := pooled, pooled
		launch.DisableSoftwareWebGL, cfg.DisableSoftwareWebGL = tc.launch, tc.claim
		if got := WarmBypass(launch, cfg); got != tc.want {
			t.Errorf("%s: WarmBypass = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestWarmBypassBlockResources(t *testing.T) {
	launch := SessionConfig{Viewport: Viewport{Width: 1280, Height: 720}}
	if got := WarmBypass(launch, launch); got != "" {
		t.Fatalf("plain session bypassed the pool: %q", got)
	}
	cfg := launch
	cfg.BlockResources = []string{"image"}
	if got := WarmBypass(launch, cfg); got != "block_resources" {
		t.Fatalf("WarmBypass = %q, want block_resources", got)
	}
}
