// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

// Stealth makes a session present as the person's own Chrome
// (docs/stealth.md): the shipped Chromium as the Chrome build it is, with
// the automation tells removed. The control plane sets it for personal
// sessions by default and when browserSettings.stealth is true; nil leaves
// the session as an automation browser.
type Stealth struct {
	// Screen is the size of the display the browser reports (the virtual
	// display's). It is larger than the window, so screen, window and
	// viewport agree the way they do on a desktop.
	Screen Viewport `json:"screen"`
	// GeoURL, when set, is where the agent asks which country the
	// session's traffic leaves from, through the session's own egress, to
	// fill the locale and time zone the session was not given
	// (CountryDefaults). It answers Cloudflare's /cdn-cgi/trace format
	// ("loc=DE") or JSON with a country code and optionally a time zone.
	GeoURL string `json:"geoURL,omitempty"`
}

// browserFrame is the height Chromium's own window frame (tab strip and
// toolbar) adds above the page on Linux.
const browserFrame = 87

// StealthTaskbar is the height of the desktop panel a stealth session's
// display reserves at its bottom edge: the display's work area (what pages
// read as screen.availHeight) is this much shorter than the screen.
const StealthTaskbar = 48

// desktopScreens are common desktop display sizes, smallest first.
var desktopScreens = []Viewport{{1366, 768}, {1440, 900}, {1536, 864}, {1600, 900}, {1920, 1080}, {2560, 1440}, {3840, 2160}}

// StealthScreen is the display a stealth session with viewport v reports:
// the smallest common desktop size whose work area (the screen above the
// panel) the whole window (the page plus the browser's frame) fits in, or
// that size rounded up to a multiple of 8 when none is large enough.
func StealthScreen(v Viewport) Viewport {
	for _, s := range desktopScreens {
		if s.Width >= v.Width && s.Height >= v.Height+browserFrame+StealthTaskbar {
			return s
		}
	}
	up := func(n int) int { return (n + 7) / 8 * 8 }
	return Viewport{Width: up(v.Width), Height: up(v.Height + browserFrame + StealthTaskbar)}
}
