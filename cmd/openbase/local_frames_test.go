// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// A payment form or calculator embedded from another site is read and used
// like the page's own content, unless OPENBASE_OOPIF turns that off.
func TestLocalMCPCrossSiteFrame(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/widget" {
			_, _ = fmt.Fprint(w, `<label>Card <input id=c></label><button onclick="document.getElementById('o').textContent='paid with '+c.value">Pay</button><div role=status id=o></div>`)
			return
		}
		// localhost and 127.0.0.1 are two sites to the browser.
		_, port, _ := strings.Cut(r.Host, ":")
		_, _ = fmt.Fprintf(w, `<h1>Checkout</h1><iframe src="http://localhost:%s/widget" width=500 height=200></iframe>`, port)
	}))
	t.Cleanup(srv.Close)
	e := newLocalEnv(t)
	m, _ := e.start()
	m.ok("navigate", map[string]any{"url": srv.URL + "/"})
	snap := m.ok("snapshot", nil)
	ref := func(what string) string {
		t.Helper()
		found := regexp.MustCompile(`\[(f\d+e\d+)\] ` + what).FindStringSubmatch(snap)
		if found == nil {
			t.Fatalf("no %s in:\n%s", what, snap)
		}
		return found[1]
	}
	m.ok("fill", map[string]any{"ref": ref("textbox Card"), "value": "4242"})
	m.ok("click", map[string]any{"ref": ref("button Pay")})
	if got := m.ok("snapshot", nil); !strings.Contains(got, "paid with 4242") {
		t.Fatalf("the frame's form was not sent:\n%s", got)
	}

	off, _ := e.start("OPENBASE_OOPIF=0")
	off.ok("navigate", map[string]any{"url": srv.URL + "/"})
	if got := off.ok("snapshot", nil); strings.Contains(got, "Card") || !strings.Contains(got, "cross-origin: content not shown") {
		t.Fatalf("with OPENBASE_OOPIF=0:\n%s", got)
	}
}
