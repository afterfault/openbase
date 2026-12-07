// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package localdisplay decides how local mode's browser shows itself:
// headless, a window on the screen, or a real window kept off the screen.
package localdisplay

import (
	"fmt"
	"os"
	"runtime"
)

// Mode is how the local browser runs.
type Mode int

const (
	// Headless runs Chrome with --headless=new: no window at all.
	Headless Mode = iota
	// Headed shows the browser's windows on the screen.
	Headed
	// Offscreen runs the full, headed browser with its windows placed off
	// the screen. New windows open there without taking the keyboard focus,
	// and pages keep rendering as if they were visible.
	Offscreen
)

// Variable is the environment variable Parse reads.
const Variable = "OPENBASE_LOCAL_HEADED"

func (m Mode) String() string {
	switch m {
	case Headed:
		return "headed"
	case Offscreen:
		return "headed, off-screen"
	}
	return "headless"
}

// Env is what Parse reads from the machine; tests replace it.
type Env struct {
	GOOS   string
	Getenv func(string) string
}

// Host is this machine.
func Host() Env { return Env{GOOS: runtime.GOOS, Getenv: os.Getenv} }

// FromEnv reads OPENBASE_LOCAL_HEADED on this machine.
func FromEnv() (Mode, error) {
	e := Host()
	return Parse(e.Getenv(Variable), e)
}

// Parse reads a value of OPENBASE_LOCAL_HEADED:
//   - "" (unset), false, 0, no: headless;
//   - true, 1, yes: a window on the screen;
//   - offscreen: a window off the screen (needs a display);
//   - auto: off the screen where that is known to work (OffscreenWorks),
//     headless elsewhere.
func Parse(v string, e Env) (Mode, error) {
	switch v {
	case "", "0", "false", "no":
		return Headless, nil
	case "1", "true", "yes":
		return Headed, nil
	case "offscreen":
		if !hasDisplay(e) {
			return Headless, fmt.Errorf("%s=offscreen needs a display, and this machine has none (no DISPLAY or WAYLAND_DISPLAY); use auto, which runs headless here", Variable)
		}
		return Offscreen, nil
	case "auto":
		if OffscreenWorks(e) {
			return Offscreen, nil
		}
		return Headless, nil
	}
	return Headless, fmt.Errorf("%s must be true, false, auto or offscreen, not %q", Variable, v)
}

// OffscreenWorks reports a desktop where Chrome keeps a window at an
// off-screen position: Windows, and X11 sessions on Linux and the BSDs.
// macOS moves windows back onto a screen, and Wayland ignores a client's
// window position, so there the window would show; auto runs headless.
func OffscreenWorks(e Env) bool {
	switch e.GOOS {
	case "windows":
		return true
	case "darwin", "ios", "android", "js", "wasip1", "plan9":
		return false
	}
	return e.Getenv("DISPLAY") != "" && e.Getenv("WAYLAND_DISPLAY") == ""
}

func hasDisplay(e Env) bool {
	switch e.GOOS {
	case "windows", "darwin":
		return true
	}
	return e.Getenv("DISPLAY") != "" || e.Getenv("WAYLAND_DISPLAY") != ""
}

// OcclusionFeature is the Chrome feature that marks a window covered or off
// the screen as hidden (document.visibilityState "hidden", no animation
// frames). An off-screen browser turns it off so pages behave as they do
// in a window a person looks at.
const OcclusionFeature = "CalculateNativeWinOcclusion"

// OffscreenArgs are the Chrome flags of an off-screen browser, besides
// adding OcclusionFeature to --disable-features. Chrome clamps the position
// to the furthest it allows, still off every screen.
func OffscreenArgs() []string {
	return []string{
		"--window-position=-32000,-32000",
		"--window-size=1280,800",
		"--disable-backgrounding-occluded-windows",
		"--disable-renderer-backgrounding",
	}
}
