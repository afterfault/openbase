// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package local

import (
	"slices"
	"strings"
	"testing"
)

// A local browser presents as the person's Chrome: no automation switch,
// AutomationControlled off, and a headless one with a desktop window and
// screen.
func TestChromeArgsPresentAsAPersonsBrowser(t *testing.T) {
	for _, headed := range []bool{false, true} {
		args := chromeArgs("/p", headed, false)
		for _, bad := range []string{"--enable-automation", "--remote-debugging-port"} {
			for _, a := range args {
				if strings.HasPrefix(a, bad) {
					t.Errorf("headed=%v: %s in %v", headed, a, args)
				}
			}
		}
		if !slices.Contains(args, "--disable-blink-features=AutomationControlled") {
			t.Errorf("headed=%v: AutomationControlled is not disabled: %v", headed, args)
		}
		headless := slices.Contains(args, "--headless=new")
		if headless == headed {
			t.Errorf("headed=%v: --headless=new present %v", headed, headless)
		}
		for _, want := range []string{"--window-size=1920,1080", "--screen-info={1920x1080}"} {
			if slices.Contains(args, want) != !headed {
				t.Errorf("headed=%v: %s present %v, want %v", headed, want, !headed, slices.Contains(args, want))
			}
		}
		// An on-screen browser opens no blank start window beside the
		// windows of its browser contexts.
		want := map[bool]string{false: "about:blank", true: "--no-startup-window"}[headed]
		if args[len(args)-1] != want {
			t.Errorf("headed=%v: last argument %q, want %s", headed, args[len(args)-1], want)
		}
		if headed && slices.Contains(args, "about:blank") {
			t.Errorf("an on-screen browser opens a blank start window: %v", args)
		}
	}
}

func TestPersonUA(t *testing.T) {
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/156.0.0.0 Safari/537.36",
			"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36", true},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/156.0.0.0 Safari/537.36 Edg/156.0.0.0",
			"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36 Edg/156.0.0.0", true},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36",
			"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36", false},
	} {
		got, ok := personUA(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("personUA(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestPersonBrands(t *testing.T) {
	got := personBrands([]map[string]any{{"brand": "Not:A-Brand", "version": "8"}, {"brand": "HeadlessChrome", "version": "156"}, {"brand": "Chromium", "version": "156"}})
	var names []string
	for _, b := range got {
		names = append(names, b["brand"].(string))
	}
	if want := []string{"Not:A-Brand", "Google Chrome", "Chromium"}; !slices.Equal(names, want) {
		t.Errorf("brands %v, want %v", names, want)
	}
}
