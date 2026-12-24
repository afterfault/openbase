// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func yes(context.Context) bool { return true }

// A page whose script never pauses answers no call. One unanswered call
// leaves the script alone (a heavy page may recover); a second one stops it,
// and the tab works again. Runtime.terminateExecution is answered even then.
func TestUnstickStopsAScriptOnTheSecondCall(t *testing.T) {
	short(t, &PingWait, 100*time.Millisecond)
	var looping atomic.Bool
	var stops atomic.Int32
	looping.Store(true)
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	b, _ := startScripted(t, func(method string, _ map[string]any) (any, string) {
		switch method {
		case "Runtime.terminateExecution":
			stops.Add(1)
			looping.Store(false)
			return map[string]any{}, ""
		case "Runtime.evaluate":
			if looping.Load() {
				<-hang
			}
			return value(1), ""
		}
		return nil, ""
	})
	if got := b.Unstick(t.Context(), "", yes); got != PageBusy || stops.Load() != 0 {
		t.Fatalf("first unanswered call: %v, %d scripts stopped; want PageBusy and none", got, stops.Load())
	}
	if n := b.StoppedNote(""); n != "" {
		t.Fatalf("a warning though nothing was stopped: %q", n)
	}
	no := func(context.Context) bool { return false }
	if got := b.Unstick(t.Context(), "", no); got != PageKept || stops.Load() != 0 {
		t.Fatalf("a script the caller may not stop: %v, %d scripts stopped; want PageKept and none", got, stops.Load())
	}
	if got := b.Unstick(t.Context(), "", yes); got != PageFreed || stops.Load() != 1 {
		t.Fatalf("second unanswered call: %v, %d scripts stopped; want PageFreed and one", got, stops.Load())
	}
	if got := b.Unstick(t.Context(), "", yes); got != PageAnswers || stops.Load() != 1 {
		t.Fatalf("a page that answers: %v, %d scripts stopped; want PageAnswers and no more", got, stops.Load())
	}
	// It answered in between, so the next hang starts over.
	looping.Store(true)
	if got := b.Unstick(t.Context(), "", yes); got != PageBusy {
		t.Fatalf("a new hang: %v, want PageBusy", got)
	}
}

func TestUnstickReportsAPageNothingHelps(t *testing.T) {
	short(t, &PingWait, 50*time.Millisecond)
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	b, _ := startScripted(t, func(method string, _ map[string]any) (any, string) {
		if strings.HasPrefix(method, "Runtime.") {
			<-hang
		}
		return nil, ""
	})
	b.Unstick(t.Context(), "", yes)
	if got := b.Unstick(t.Context(), "", yes); got != PageHung {
		t.Fatalf("a dead page: %v, want PageHung", got)
	}
	if got := b.Unstick(t.Context(), "t99", yes); got != PageHung {
		t.Fatalf("a tab that is gone: %v, want PageHung", got)
	}
}

// Tidying up after a call used to have no time limit, so on a page that
// stopped answering the call kept its tab forever and every later call
// failed with "still busy".
func TestCleanupEndsOnAHungPage(t *testing.T) {
	short(t, &cleanupWait, 50*time.Millisecond)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	ctx, done := cleanup(cancelled)
	defer done()
	if ctx.Err() != nil {
		t.Fatal("cleanup does not run after a cancelled call")
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup has no time limit")
	}
}

// The same with a real page in an endless loop.
func TestRealUnstickEndlessLoop(t *testing.T) {
	short(t, &PingWait, time.Second)
	b, base := realBrowser(t, map[string]string{"/": `<title>Loop</title><p id=p>kept</p>
<script>setTimeout(() => { for (;;) {} }, 1500)</script>`})
	open(t, b, base+"/")
	time.Sleep(2 * time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if got := b.Unstick(ctx, "", yes); got != PageBusy {
		t.Fatalf("first: %v, want PageBusy", got)
	}
	if got := b.Unstick(ctx, "", yes); got != PageFreed {
		t.Fatalf("second: %v, want PageFreed", got)
	}
	text, _, err := b.Extract(ctx, "", Target{}, true, false, 0)
	if err != nil || !strings.Contains(text, "kept") {
		t.Fatalf("extract after the loop was stopped: %q, %v", text, err)
	}
	// What it shows may be cut off, and nothing on the page says so.
	if n := b.StoppedNote(""); !strings.Contains(n, "page may be incomplete") {
		t.Fatalf("no warning on a page whose script was stopped: %q", n)
	}
	open(t, b, base+"/?again")
	if n := b.StoppedNote(""); n != "" {
		t.Fatalf("the warning outlived the page: %q", n)
	}
}

// Text in block elements inside cells, headings, links and list items stays
// where it is on the page.
func TestRealExtractKeepsBlocksInTheirPlace(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/": `<title>T</title><main>
<h4><div>Asked</div></h4>
<table><tr><th><div>Plan</div></th><th><p>Price</p></th></tr>
<tr><td><div><p>Basic</p></div></td><td><div>$5</div><div>a month</div></td></tr></table>
<ul><li>Fruit<ul><li>Apple</li></ul></li></ul>
<a href="/card"><h3>Card</h3><p>Details</p></a></main>`})
	open(t, b, base+"/")
	got, _, err := b.Extract(t.Context(), "", Target{}, true, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"#### Asked", "| Plan | Price |\n| --- | --- |\n| Basic | $5 a month |", "- Fruit\n- Apple", "[Card Details](" + base + "/card)"} {
		if !strings.Contains(got, want) {
			t.Errorf("extract lacks %q:\n%s", want, got)
		}
	}
}
