// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package local

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

// A headless local browser tells sites what the same browser with a window
// would: no HeadlessChrome in the User-Agent header, navigator.userAgent,
// a worker's navigator.userAgent or the client hints, with the browser's
// own brands and full versions kept, navigator.webdriver false and a
// desktop screen. It holds after a cross-site navigation, which changes
// the renderer process.
func TestHeadlessPresentsAsChrome(t *testing.T) {
	chrome := testChrome(t)
	var mu sync.Mutex
	var headers []http.Header
	page := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		h := r.Header.Clone()
		h.Set("X-Path", r.URL.Path)
		headers = append(headers, h)
		mu.Unlock()
		if r.URL.Path == "/worker.js" {
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = fmt.Fprint(w, "postMessage(navigator.userAgent)")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Accept-CH", "Sec-CH-UA-Full-Version-List")
		_, _ = fmt.Fprint(w, "<title>p</title><p>page</p>")
	})
	// Two sites: 127.0.0.1 and localhost (both secure contexts).
	a := httptest.NewServer(page)
	defer a.Close()
	ln, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	b := httptest.NewUnstartedServer(page)
	b.Listener = ln
	b.Start()
	defer b.Close()
	bURL := strings.Replace(b.URL, "127.0.0.1", "localhost", 1)

	dir, _ := startDaemon(t, DaemonOptions{Grace: 200 * time.Millisecond, Idle: time.Minute})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	c, err := Dial(ctx, ClientOptions{Dir: dir, Spawn: noSpawn})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rep, err := c.Lease(ctx, DefaultProfile, false, chrome)
	if err != nil {
		t.Fatal(err)
	}
	br, err := browser.ConnectContext(ctx, "c", rep.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer br.Close()

	const probe = `(async () => {
		const w = await new Promise((ok) => { const x = new Worker("/worker.js"); x.onmessage = (e) => ok(e.data); });
		const h = await navigator.userAgentData.getHighEntropyValues(["fullVersionList"]);
		return {ua: navigator.userAgent, worker: w, webdriver: navigator.webdriver,
			brands: navigator.userAgentData.brands.map((b) => b.brand), full: h.fullVersionList.map((b) => b.brand + "/" + b.version),
			screen: [screen.width, screen.height]};
	})()`
	for _, u := range []string{a.URL + "/one", a.URL + "/two", bURL + "/three"} {
		if _, err := br.Navigate(ctx, "", u, 20*time.Second); err != nil {
			t.Fatalf("navigate %s: %v", u, err)
		}
		raw, err := br.Evaluate(ctx, "", probe)
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		var got struct {
			UA, Worker string
			Webdriver  bool
			Brands     []string
			Full       []string
			Screen     []int
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("%s: %v in %s", u, err, raw)
		}
		for _, s := range []string{got.UA, got.Worker} {
			if strings.Contains(s, "Headless") || !strings.Contains(s, "Chrome/") {
				t.Errorf("%s: user agent %q", u, s)
			}
		}
		if got.Webdriver {
			t.Errorf("%s: navigator.webdriver is true", u)
		}
		if len(got.Brands) < 2 || len(got.Full) != len(got.Brands) || strings.Contains(strings.Join(got.Brands, ","), "Headless") {
			t.Errorf("%s: brands %v, full version list %v", u, got.Brands, got.Full)
		}
		if len(got.Screen) != 2 || got.Screen[0] != 1920 || got.Screen[1] != 1080 {
			t.Errorf("%s: screen %v, want 1920x1080", u, got.Screen)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(headers) < 6 {
		t.Fatalf("%d requests, want 3 pages and 3 workers", len(headers))
	}
	full := false
	for _, h := range headers {
		ua, ch := h.Get("User-Agent"), h.Get("Sec-CH-UA")
		// Chrome sends no client hints with a worker's script.
		doc := h.Get("X-Path") != "/worker.js"
		if strings.Contains(ua, "Headless") || !strings.Contains(ua, "Chrome/") || (doc && ch == "") || strings.Contains(ch, "Headless") {
			t.Errorf("%s: User-Agent %q, Sec-CH-UA %q", h.Get("X-Path"), ua, ch)
		}
		full = full || h.Get("Sec-CH-UA-Full-Version-List") != ""
	}
	if !full {
		t.Error("no request sent Sec-CH-UA-Full-Version-List after the page asked for it")
	}
}
