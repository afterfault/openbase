// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import "testing"

func TestStealthScreen(t *testing.T) {
	for _, c := range []struct{ in, want Viewport }{
		{Viewport{1024, 768}, Viewport{1920, 1080}},
		{Viewport{1280, 720}, Viewport{1440, 900}},
		{Viewport{1366, 600}, Viewport{1366, 768}},
		{Viewport{1920, 1080}, Viewport{2560, 1440}},
		{Viewport{7680, 4320}, Viewport{7680, 4456}},
	} {
		got := StealthScreen(c.in)
		if got != c.want {
			t.Errorf("StealthScreen(%v) = %v, want %v", c.in, got, c.want)
		}
		if got.Width < c.in.Width || got.Height < c.in.Height+browserFrame+StealthTaskbar {
			t.Errorf("window %v does not fit the work area of %v", c.in, got)
		}
	}
}

func TestWarmBypassStealth(t *testing.T) {
	if why := WarmBypass(SessionConfig{}, SessionConfig{Stealth: &Stealth{}}); why != "stealth" {
		t.Fatalf("a stealth session would use a pooled automation browser: %q", why)
	}
}
