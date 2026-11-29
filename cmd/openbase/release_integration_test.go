// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/store"
)

// A release answers once the session's record is final; the sandbox is torn
// down after it, without the caller waiting.
func TestReleaseReturnsBeforeTeardown(t *testing.T) {
	f := newStack(t)
	for range 3 {
		b := f.create(t, f.key, `{"browserSettings":{"recordSession":true}}`)
		probe := time.Now()
		_ = f.extraOf(t, f.key, b.ID)
		t.Logf("a GET took %s", time.Since(probe).Round(time.Millisecond))
		start := time.Now()
		var got browser
		f.json(t.Context(), "POST", "/v1/sessions/"+b.ID, f.key, `{"status":"REQUEST_RELEASE"}`).expect(t, 200, &got)
		took := time.Since(start)
		t.Logf("release answered in %s", took.Round(time.Millisecond))
		if got.Status != store.Completed {
			t.Fatalf("release answered with status %s", got.Status)
		}
		if took > 2*time.Second {
			t.Errorf("release took %s, want under 2s", took)
		}
		if v := f.extraOf(t, f.key, b.ID); v.Status != store.Completed {
			t.Fatalf("session after release: %s", v.Status)
		}
		waitFor(t, "the sandbox torn down", 30*time.Second, func() bool { return len(containerNames(t, f.network)) == 0 })
	}
}
