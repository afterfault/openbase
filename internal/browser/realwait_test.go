// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// TestRealSelectorWaitIsBounded: the wait for an element ends at the
// per-call limit, and the error says how long it waited.
func TestRealSelectorWaitIsBounded(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/late": lateHTML})
	open(t, b, base+"/late")
	start := time.Now()
	err := b.Click(t.Context(), "", Target{Selector: "#never", Wait: 300 * time.Millisecond}, ClickOptions{})
	var nm *NoMatchError
	if !errors.As(err, &nm) || !strings.Contains(err.Error(), "waited") {
		t.Fatalf("got %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("a 300 ms wait took %v", d)
	}
	// Too short for the late button, which the default wait finds.
	open(t, b, base+"/late")
	if err := b.Click(t.Context(), "", Target{Selector: "#late", Wait: 50 * time.Millisecond}, ClickOptions{}); !errors.As(err, &nm) {
		t.Fatalf("a 50 ms wait found a button rendered at 600 ms: %v", err)
	}
	if err := b.Click(t.Context(), "", Target{Selector: "#late"}, ClickOptions{}); err != nil {
		t.Fatal(err)
	}
	// An invalid selector fails at once instead of waiting.
	start = time.Now()
	if err := b.Click(t.Context(), "", Target{Selector: "button[["}, ClickOptions{}); err == nil || !strings.Contains(err.Error(), "invalid selector") {
		t.Fatalf("got %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("an invalid selector took %v", d)
	}
}

func TestCoveredErrorWording(t *testing.T) {
	e := &CoveredError{Target: Target{Ref: "e5"}, Cover: "div#cb", Dismiss: []string{`button "Close" [ref=e9]`, `button "Accept all" [ref=e7]`}}
	want := `element e5 is covered by div#cb at its center; it looks like a banner or dialog, likely closed by button "Close" [ref=e9] (its other buttons: button "Accept all" [ref=e7]): click one, then retry; or pass force=true`
	if e.Error() != want {
		t.Fatalf("got  %s\nwant %s", e.Error(), want)
	}
	plain := &CoveredError{Target: Target{Ref: "e5"}, Cover: "img"}
	if !strings.HasSuffix(plain.Error(), "close or scroll past it first, or pass force=true") {
		t.Fatal(plain.Error())
	}
}
