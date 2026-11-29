// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
)

func stealthCfg() config.Agent {
	var cfg config.Agent
	cfg.Browser.Viewport = contract.Viewport{Width: 1280, Height: 720}
	cfg.Browser.Stealth = &contract.Stealth{Screen: contract.StealthScreen(cfg.Browser.Viewport)}
	return cfg
}

// No session, stealth or not, carries the switches that make Chromium
// announce automation (navigator.webdriver, the infobar, HeadlessChrome).
func TestFlagsNeverAnnounceAutomation(t *testing.T) {
	for _, cfg := range []config.Agent{{}, stealthCfg()} {
		cfg.Browser.Viewport = contract.Viewport{Width: 1280, Height: 720}
		for _, a := range flags(cfg, "/tmp/p", nil) {
			if a == "--enable-automation" || strings.HasPrefix(a, "--headless") || a == "--remote-debugging-pipe" {
				t.Fatalf("flags announce automation: %s", a)
			}
		}
	}
}

func TestStealthFlags(t *testing.T) {
	plain := stealthCfg()
	plain.Browser.Stealth = nil
	if args := flags(plain, "/tmp/p", nil); slices.Contains(args, "--disable-blink-features=AutomationControlled") {
		t.Fatalf("an automation session got stealth flags: %v", args)
	}
	args := flags(stealthCfg(), "/tmp/p", nil)
	for _, want := range stealthFlags {
		if !slices.Contains(args, want) {
			t.Fatalf("stealth flag %s missing: %v", want, args)
		}
	}
	if args[len(args)-1] != "about:blank" {
		t.Fatalf("start page must stay last: %v", args)
	}
}

// A stealth display is a desktop screen the whole window fits on, so
// screen, outer window and viewport agree; an automation display is the
// viewport.
func TestStealthDisplay(t *testing.T) {
	cfg := stealthCfg()
	if got := strings.Join(xvfbArgs(cfg.Browser), " "); got != ":99 -screen 0 1440x900x24 -dpi 96 -nolisten tcp -noreset" {
		t.Fatalf("stealth display = %s", got)
	}
	cfg.Browser.Stealth = nil
	if got := strings.Join(xvfbArgs(cfg.Browser), " "); got != ":99 -screen 0 1280x720x24 -dpi 96 -nolisten tcp -noreset" {
		t.Fatalf("automation display = %s", got)
	}
	// A screen smaller than the viewport (an older control plane) is
	// replaced by one the window fits on.
	cfg = stealthCfg()
	cfg.Browser.Stealth.Screen = contract.Viewport{Width: 800, Height: 600}
	if s := xvfbScreen(cfg.Browser); s.Width < 1280 || s.Height < 720 {
		t.Fatalf("display %v is smaller than the viewport", s)
	}
}

func TestStealthAcceptLanguages(t *testing.T) {
	cfg := stealthCfg()
	cfg.Browser.Locale = "de-DE"
	if got := acceptLanguages(cfg.Browser); got != "de-DE,de" {
		t.Fatalf("stealth languages = %q", got)
	}
	cfg.Browser.Stealth = nil
	if got := acceptLanguages(cfg.Browser); got != "de-DE" {
		t.Fatalf("automation languages = %q", got)
	}
}

func TestStealthRefusesHeadlessShell(t *testing.T) {
	cfg := stealthCfg()
	if _, err := browserBinary(contract.BrowserFlavorHeadlessShell, &cfg.Browser); err == nil {
		t.Fatal("a stealth session started on chrome-headless-shell")
	}
	if bin, err := browserBinary("", &cfg.Browser); err != nil || bin != "chromium" {
		t.Fatalf("default image: %q, %v", bin, err)
	}
}

// The brand lists match what Google Chrome reported for these versions
// (Sec-CH-UA as Chrome sent it).
func TestChromeBrands(t *testing.T) {
	for major, want := range map[int]string{
		120: `"Not_A Brand";v="8", "Chromium";v="120", "Google Chrome";v="120"`,
		124: `"Chromium";v="124", "Google Chrome";v="124", "Not-A.Brand";v="99"`,
		126: `"Not/A)Brand";v="8", "Chromium";v="126", "Google Chrome";v="126"`,
		131: `"Google Chrome";v="131", "Chromium";v="131", "Not_A Brand";v="24"`,
	} {
		var parts []string
		for _, b := range chromeBrands(major, strconvItoa(major)) {
			parts = append(parts, `"`+b.Brand+`";v="`+b.Version+`"`)
		}
		if got := strings.Join(parts, ", "); got != want {
			t.Errorf("Chrome %d brands = %s, want %s", major, got, want)
		}
	}
}

func strconvItoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestChromeMetadata(t *testing.T) {
	m, err := chromeMetadata("Chrome/131.0.6778.85", "6.8.0")
	if err != nil {
		t.Fatal(err)
	}
	full := m["fullVersionList"].([]brand)
	if full[0] != (brand{"Google Chrome", "131.0.6778.85"}) || full[2] != (brand{"Not_A Brand", "24.0.0.0"}) {
		t.Fatalf("full version list = %v", full)
	}
	if m["platform"] != "Linux" || m["fullVersion"] != "131.0.6778.85" || m["platformVersion"] != "6.8.0" {
		t.Fatalf("metadata = %v", m)
	}
	if _, err := chromeMetadata("HeadlessChrome/x", ""); err == nil {
		t.Fatal("an unparsable product was accepted")
	}
}

// TestWorkAreaOnXvfb sets the work area on a real Xvfb started with
// xvfbArgs and reads it back from a new connection, as Chromium does when
// it starts. Without -noreset, Xvfb resets when setWorkArea disconnects
// and the property is gone.
func TestWorkAreaOnXvfb(t *testing.T) {
	xvfb, err := exec.LookPath("Xvfb")
	if err != nil {
		t.Skip("Xvfb is not installed")
	}
	xprop, err := exec.LookPath("xprop")
	if err != nil {
		t.Skip("xprop is not installed")
	}
	n := 150 + os.Getpid()%300
	cfg := contract.SessionConfig{Viewport: contract.Viewport{Width: 1024, Height: 768}, Stealth: &contract.Stealth{}}
	args := xvfbArgs(cfg)
	args[0] = fmt.Sprintf(":%d", n)
	cmd := exec.Command(xvfb, args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var werr error
	exited := make(chan struct{})
	go func() { werr = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
	s := xvfbScreen(cfg)
	// A loaded host can take a while to bring Xvfb up.
	deadline := time.Now().Add(30 * time.Second)
	for {
		err = setWorkArea(t.Context(), n, s.Width, s.Height, contract.StealthTaskbar)
		if err == nil {
			break
		}
		select {
		case <-exited:
			t.Fatalf("Xvfb :%d exited: %v", n, werr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	out, err := exec.Command(xprop, "-display", fmt.Sprintf(":%d", n), "-root", "_NET_WORKAREA").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := fmt.Sprintf("_NET_WORKAREA(CARDINAL) = 0, 0, %d, %d", s.Width, s.Height-contract.StealthTaskbar)
	if got := strings.TrimSpace(string(out)); got != want {
		t.Fatalf("work area %q, want %q", got, want)
	}
}
