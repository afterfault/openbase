// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"slices"
	"strings"
	"testing"
)

// countPrefix counts the flags that start with p.
func countPrefix(args []string, p string) int {
	n := 0
	for _, a := range args {
		if strings.HasPrefix(a, p) {
			n++
		}
	}
	return n
}

func TestChromeArgsHeadlessUnchanged(t *testing.T) {
	args := chromeArgs("/p", false, false)
	if !slices.Contains(args, "--headless=new") {
		t.Fatalf("headless lost --headless=new: %v", args)
	}
	if countPrefix(args, "--window-position") != 0 || slices.Contains(args, "--disable-renderer-backgrounding") {
		t.Fatalf("headless picked up off-screen flags: %v", args)
	}
	if !slices.Contains(args, "--disable-features=Translate,MediaRouter,OptimizationHints") {
		t.Fatalf("headless --disable-features changed: %v", args)
	}
}

func TestChromeArgsHeadedStaysOnScreen(t *testing.T) {
	args := chromeArgs("/p", true, false)
	if slices.Contains(args, "--headless=new") || countPrefix(args, "--window-position") != 0 {
		t.Fatalf("an on-screen browser must have no headless or off-screen flags: %v", args)
	}
}

func TestChromeArgsOffscreen(t *testing.T) {
	// offscreen wins over headed=false: an off-screen browser is headed.
	for _, headed := range []bool{false, true} {
		args := chromeArgs("/p", headed, true)
		if slices.Contains(args, "--headless=new") {
			t.Fatalf("off-screen browser runs headless: %v", args)
		}
		if !slices.Contains(args, "--window-position=-32000,-32000") {
			t.Fatalf("off-screen browser has no off-screen position: %v", args)
		}
		// Chrome reads only the last --disable-features: there must be
		// exactly one, keeping the features turned off before.
		if n := countPrefix(args, "--disable-features="); n != 1 {
			t.Fatalf("%d --disable-features flags, want 1: %v", n, args)
		}
		if !slices.Contains(args, "--disable-features=Translate,MediaRouter,OptimizationHints,CalculateNativeWinOcclusion") {
			t.Fatalf("occlusion feature not merged into the one --disable-features: %v", args)
		}
		if args[len(args)-1] != "about:blank" {
			t.Fatalf("the start URL must stay last: %v", args)
		}
	}
}

func TestDisplayModeNames(t *testing.T) {
	for _, c := range []struct {
		headed, offscreen bool
		want              string
	}{{false, false, "headless"}, {true, false, "headed"}, {true, true, "headed, off-screen"}, {false, true, "headed, off-screen"}} {
		if got := displayMode(c.headed, c.offscreen); got != c.want {
			t.Errorf("displayMode(%v, %v) = %q, want %q", c.headed, c.offscreen, got, c.want)
		}
	}
}

// The on-screen browser is where a person takes over (handoff, consent): a
// request must never be able to move it off the screen.
func TestLeaseDisplayWindowAlwaysOnScreen(t *testing.T) {
	for _, r := range []Request{
		{Op: "lease", Window: true, Offscreen: true},
		{Op: "lease", Window: true, Offscreen: true, Headed: false},
		{Op: "lease", Window: true, Consent: true, Offscreen: true},
		{Op: "lease", Window: true},
	} {
		leaseDisplay(&r)
		if !r.Headed || r.Offscreen {
			t.Errorf("window lease %+v: headed %v offscreen %v; want headed, on the screen", r, r.Headed, r.Offscreen)
		}
	}
	r := Request{Op: "lease", Offscreen: true}
	leaseDisplay(&r)
	if !r.Headed || !r.Offscreen {
		t.Errorf("off-screen lease: %+v", r)
	}
	r = Request{Op: "lease"}
	leaseDisplay(&r)
	if r.Headed || r.Offscreen {
		t.Errorf("a plain lease changed: %+v", r)
	}
}
