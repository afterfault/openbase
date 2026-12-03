// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package main

import (
	"os"
	"strings"
	"testing"
)

// The local handoff tool opens the page in a window, returns when Done is
// clicked, and the session keeps what the window set.
func TestLocalMCPHandoff(t *testing.T) {
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		t.Skip("handoff opens a window: run under xvfb-run")
	}
	e := newLocalEnv(t)
	site := localFixture(t)
	a, _ := e.start("OPENBASE_TEST_CLICK=done")
	a.ok("navigate", map[string]any{"url": site.URL + "/"})
	a.ok("evaluate", map[string]any{"expression": "document.cookie = 'agent=1; path=/; max-age=600'"})
	out := a.ok("handoff", map[string]any{"url": site.URL + "/signed-in", "message": "sign in"})
	for _, want := range []string{"Handed back after", "the person pressed Done", "Now at " + site.URL + "/signed-in"} {
		if !strings.Contains(out, want) {
			t.Fatalf("handoff: %q not in:\n%s", want, out)
		}
	}
	if got := a.ok("evaluate", map[string]any{"expression": "document.cookie"}); !strings.Contains(got, "agent=1") {
		t.Fatalf("the session lost its cookie across the handoff: %s", got)
	}
}
