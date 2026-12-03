// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package onscreen

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/local"
)

// No site starts ticked: the person ticks each one.
func TestConsentPageStartsUnticked(t *testing.T) {
	page := consentPage(ConsentRequest{Browser: "Chrome", Source: "Default", Target: "session",
		Domains: []ConsentDomain{{Domain: "example.com", Cookies: 2}, {Domain: "example.org", Cookies: 1}}})
	if strings.Count(page, `type="checkbox"`) != 2 {
		t.Fatalf("want two sites listed:\n%s", page)
	}
	if strings.Contains(page, "checked>") || strings.Contains(page, " checked") {
		t.Fatalf("a site starts ticked:\n%s", page)
	}
}

// openConsent opens a consent window from a daemon of the test's own.
func openConsent(t *testing.T) (*Window, context.Context) {
	t.Helper()
	chrome := os.Getenv("OPENBASE_TEST_CHROME")
	if chrome == "" {
		t.Skip("no browser: set OPENBASE_TEST_CHROME")
	}
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" && os.Getenv("OS") != "Windows_NT" {
		t.Skip("the consent page opens a window: run under xvfb-run")
	}
	dir, err := os.MkdirTemp("", "obc") // socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- local.RunDaemon(ctx, local.DaemonOptions{Dir: dir, Ready: func() { close(ready) }})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	}
	c, err := local.Dial(ctx, local.ClientOptions{Dir: dir, NoSpawn: true})
	if err != nil {
		t.Fatal(err)
	}
	w, err := OpenConsent(ctx, c, "", chrome, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		w.Close(ctx)
		c.Close()
		cancel()
		if err := <-done; err != nil {
			t.Logf("daemon: %v", err)
		}
		_ = os.RemoveAll(dir)
	})
	return w, ctx
}

// Allow does nothing until the page has been shown and focused for
// ArmDelay: a click that lands sooner is ignored, a later one counts.
func TestAllowWaitsAfterThePageIsShown(t *testing.T) {
	w, ctx := openConsent(t)
	answers := make(chan ConsentAnswer, 1)
	errs := make(chan error, 1)
	go func() {
		a, err := w.Consent(ctx, ConsentRequest{Browser: "Chrome", Source: "Default", Target: "session",
			Domains: []ConsentDomain{{Domain: "example.com", Cookies: 2}}, Timeout: time.Minute})
		if err != nil {
			errs <- err
			return
		}
		answers <- a
	}()
	eval := func(expr string, out any) {
		t.Helper()
		raw, err := w.b.Evaluate(ctx, w.tab, expr)
		if err != nil {
			t.Fatalf("%s: %v", expr, err)
		}
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s: %s: %v", expr, raw, err)
		}
	}
	if err := w.ClickElement(ctx, `document.querySelector("input[type=checkbox]")`); err != nil {
		t.Fatal(err)
	}
	// The page was just shown again: Allow is inactive.
	var off bool
	eval(`(() => { since = performance.now(); sync(); return document.getElementById("allow").disabled; })()`, &off)
	if !off {
		t.Fatal("Allow is active right after the page is shown")
	}
	if err := w.ClickElement(ctx, `document.getElementById("allow")`); err != nil {
		t.Fatal(err)
	}
	var elapsed float64
	eval(`performance.now() - since`, &elapsed)
	if elapsed >= float64(ArmDelay.Milliseconds()) {
		t.Skipf("the click took %.0f ms to land: the machine is too slow to test the early click", elapsed)
	}
	select {
	case a := <-answers:
		t.Fatalf("a click %.0f ms after the page was shown answered it: %+v", elapsed, a)
	case err := <-errs:
		t.Fatal(err)
	case <-time.After(ArmDelay + 500*time.Millisecond):
	}
	// Once armed, a click counts.
	for deadline := time.Now().Add(10 * time.Second); ; {
		eval(`document.getElementById("allow").disabled`, &off)
		if !off {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Allow did not become active: is the window focused?")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := w.ClickElement(ctx, `document.getElementById("allow")`); err != nil {
		t.Fatal(err)
	}
	select {
	case a := <-answers:
		if !a.Allowed || len(a.Domains) != 1 || a.Domains[0] != "example.com" {
			t.Fatalf("answer %+v", a)
		}
	case err := <-errs:
		t.Fatal(err)
	case <-time.After(20 * time.Second):
		t.Fatal("Allow, once active, did not answer the page")
	}
}
