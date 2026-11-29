// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// stealthFlags are the Chromium switches a stealth session adds
// (docs/stealth.md). The agent never passes --enable-automation (which sets
// navigator.webdriver and shows the automation infobar) to any session;
// AutomationControlled is the Blink feature behind navigator.webdriver for
// a browser under remote debugging. The window opens at the display's
// origin, as a maximized desktop window does.
var stealthFlags = []string{"--disable-blink-features=AutomationControlled", "--window-position=0,0"}

// xvfbArgs is the virtual display's command line. An automation browser's
// display is its viewport; a stealth session's is a desktop-sized screen
// the whole window fits on, so screen, window and viewport agree.
// -noreset keeps the server, and the root window properties setWorkArea
// sets, when its last client disconnects: by default Xvfb resets then,
// and setWorkArea's own connection is the last client before Chromium's.
func xvfbArgs(b contract.SessionConfig) []string {
	s := xvfbScreen(b)
	return []string{":99", "-screen", "0", fmt.Sprintf("%dx%dx24", s.Width, s.Height), "-dpi", "96", "-nolisten", "tcp", "-noreset"}
}

// waitWorkArea sets the stealth display's work area (setWorkArea) once
// Xvfb accepts clients, before Chromium starts and reads it.
func waitWorkArea(ctx context.Context, b contract.SessionConfig) error {
	s := xvfbScreen(b)
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := setWorkArea(ctx, 99, s.Width, s.Height, contract.StealthTaskbar)
		if err == nil || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// xvfbScreen is the virtual display's size for b.
func xvfbScreen(b contract.SessionConfig) contract.Viewport {
	if b.Stealth == nil {
		return b.Viewport
	}
	if s := b.Stealth.Screen; s.Width >= b.Viewport.Width && s.Height >= b.Viewport.Height {
		return s
	}
	return contract.StealthScreen(b.Viewport)
}

// acceptLanguages is the profile's language list for b: its locale, and
// for a stealth session the locale followed by its base language, the list
// Chrome itself keeps for a person who picked one language ("de-DE,de"),
// so Accept-Language and navigator.languages read like a real install.
func acceptLanguages(b contract.SessionConfig) string {
	l := b.Locale
	if b.Stealth == nil || l == "" {
		return l
	}
	if base, _, ok := strings.Cut(l, "-"); ok && base != "" {
		return l + "," + base
	}
	return l
}
