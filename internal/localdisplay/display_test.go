// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localdisplay

import (
	"strings"
	"testing"
)

func env(goos string, vars map[string]string) Env {
	return Env{GOOS: goos, Getenv: func(k string) string { return vars[k] }}
}

func TestParse(t *testing.T) {
	x11 := map[string]string{"DISPLAY": ":0"}
	wayland := map[string]string{"DISPLAY": ":0", "WAYLAND_DISPLAY": "wayland-0"}
	cases := []struct {
		v    string
		e    Env
		want Mode
	}{
		// Unset stays headless everywhere: the default does not change.
		{"", env("windows", nil), Headless},
		{"", env("linux", x11), Headless},
		{"false", env("windows", nil), Headless},
		{"0", env("darwin", nil), Headless},
		{"no", env("linux", x11), Headless},
		{"true", env("linux", nil), Headed},
		{"1", env("windows", nil), Headed},
		{"yes", env("darwin", nil), Headed},
		{"auto", env("windows", nil), Offscreen},
		{"auto", env("linux", x11), Offscreen},
		{"auto", env("freebsd", x11), Offscreen},
		// No display: auto must not start a headed browser that cannot open.
		{"auto", env("linux", nil), Headless},
		// Wayland and macOS would show the window: headless instead.
		{"auto", env("linux", wayland), Headless},
		{"auto", env("linux", map[string]string{"WAYLAND_DISPLAY": "wayland-0"}), Headless},
		{"auto", env("darwin", nil), Headless},
		{"offscreen", env("windows", nil), Offscreen},
		{"offscreen", env("linux", x11), Offscreen},
	}
	for _, c := range cases {
		got, err := Parse(c.v, c.e)
		if err != nil || got != c.want {
			t.Errorf("Parse(%q, %s %v) = %v, %v; want %v", c.v, c.e.GOOS, c.e.Getenv("DISPLAY"), got, err, c.want)
		}
	}
}

// Unknown values and an off-screen browser with no display fail closed with
// an error naming the fix, never silently picking a mode.
func TestParseRefuses(t *testing.T) {
	for _, v := range []string{"Auto", "AUTO", "on", "headless", " auto", "auto ", "offscreen\n", "2", "TRUE"} {
		if _, err := Parse(v, env("windows", nil)); err == nil || !strings.Contains(err.Error(), Variable) {
			t.Errorf("Parse(%q) = %v; want an error naming %s", v, err, Variable)
		}
	}
	if _, err := Parse("offscreen", env("linux", nil)); err == nil || !strings.Contains(err.Error(), "auto") {
		t.Errorf("offscreen with no display: %v; want an error pointing at auto", err)
	}
}

func TestOffscreenArgsPlaceTheWindowOffScreen(t *testing.T) {
	args := strings.Join(OffscreenArgs(), " ")
	for _, want := range []string{"--window-position=-32000,-32000", "--disable-backgrounding-occluded-windows"} {
		if !strings.Contains(args, want) {
			t.Errorf("OffscreenArgs lacks %s: %s", want, args)
		}
	}
	// --disable-features is the caller's, merged into its one flag: Chrome
	// reads only the last --disable-features it is given.
	if strings.Contains(args, "--disable-features") || strings.Contains(args, "--headless") {
		t.Errorf("OffscreenArgs must not carry --disable-features or --headless: %s", args)
	}
}

func TestModeString(t *testing.T) {
	if Headless.String() != "headless" || Headed.String() != "headed" || Offscreen.String() != "headed, off-screen" {
		t.Fatal(Headless.String(), Headed.String(), Offscreen.String())
	}
}
