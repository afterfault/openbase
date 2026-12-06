// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// short sets a package wait for one test.
func short(t *testing.T, v *time.Duration, d time.Duration) {
	t.Helper()
	old := *v
	*v = d
	t.Cleanup(func() { *v = old })
}

// TestScreenshotOfTabThatNeverPaints: Chromium never answers
// Page.captureScreenshot on a tab that paints no frame (a navigation that
// became a download, a frozen renderer). The capture must give up within
// PaintWait, say why, and leave the tab free for the next call.
func TestScreenshotOfTabThatNeverPaints(t *testing.T) {
	short(t, &PaintWait, 300*time.Millisecond)
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	var painting atomic.Bool
	b, _ := startScripted(t, func(method string, _ map[string]any) (any, string) {
		switch method {
		case "Page.captureScreenshot":
			if !painting.Load() {
				<-stuck // no frame: no answer, ever
			}
			return map[string]any{"data": "iVBORw0KGgo="}, ""
		case "Runtime.evaluate":
			return value("complete"), ""
		}
		return nil, ""
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	start := time.Now()
	_, err := b.Screenshot(ctx, "", ScreenshotOptions{Format: "png"})
	var np *NoPaintError
	if !errors.As(err, &np) {
		t.Fatalf("screenshot of a tab that never paints: %v, want a NoPaintError", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("screenshot gave up after %s, want about PaintWait", took)
	}
	if !strings.Contains(err.Error(), "snapshot or extract") {
		t.Fatalf("the error does not say what to do instead: %v", err)
	}
	// The tab is free again: the next call acts at once.
	painting.Store(true)
	if _, err := b.Screenshot(ctx, "", ScreenshotOptions{Format: "png"}); err != nil {
		t.Fatalf("screenshot after the stuck one: %v", err)
	}
}

// TestScreenshotCallerCancelIsNotNoPaint: a caller that cancels before
// PaintWait gets its own error, not a claim that the page did not paint.
func TestScreenshotCallerCancelIsNotNoPaint(t *testing.T) {
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	b, _ := startScripted(t, func(method string, _ map[string]any) (any, string) {
		if method == "Page.captureScreenshot" {
			<-stuck
		}
		if method == "Runtime.evaluate" {
			return value("complete"), ""
		}
		return nil, ""
	})
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, err := b.Screenshot(ctx, "", ScreenshotOptions{Format: "png"})
	var np *NoPaintError
	if errors.As(err, &np) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled capture: %v, want the caller's deadline", err)
	}
}

// TestAcquireGivesUpOnAHeldTab: a call that never releases a tab used to
// block every later call on it until the client gave up. Now a waiter
// fails after TabBusyWait with a BusyError that says how long the tab was
// held, and the tab is usable once released.
func TestAcquireGivesUpOnAHeldTab(t *testing.T) {
	short(t, &TabBusyWait, 200*time.Millisecond)
	b, _ := startScripted(t, func(string, map[string]any) (any, string) { return nil, "" })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	held, err := b.acquire(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = b.acquire(ctx, "")
	var be *BusyError
	if !errors.As(err, &be) {
		t.Fatalf("second acquire: %v, want a BusyError", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("acquire waited %s, want about TabBusyWait", took)
	}
	if be.Held < 150*time.Millisecond || !strings.Contains(err.Error(), "new tab") {
		t.Fatalf("busy error: held %s, %v", be.Held, err)
	}
	b.release(held)
	again, err := b.acquire(ctx, "")
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	b.release(again)
}

// TestAcquireWaitsForAShortHold: a call that finishes within TabBusyWait
// still hands the tab to the waiter, as before (a read waits for navigate).
func TestAcquireWaitsForAShortHold(t *testing.T) {
	short(t, &TabBusyWait, 2*time.Second)
	b, _ := startScripted(t, func(string, map[string]any) (any, string) { return nil, "" })
	ctx := t.Context()
	held, err := b.acquire(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		b.release(held)
	}()
	tab, err := b.acquire(ctx, "")
	if err != nil {
		t.Fatalf("acquire after a short hold: %v", err)
	}
	b.release(tab)
}
