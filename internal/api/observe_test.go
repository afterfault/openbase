// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/config"
)

func TestLiveMethodsAllowOnlyViewing(t *testing.T) {
	for _, m := range []string{"Page.startScreencast", "Input.dispatchMouseEvent", "Input.dispatchKeyEvent", "Page.navigate"} {
		if !liveMethods[m] {
			t.Errorf("%s should be allowed", m)
		}
	}
	for _, m := range []string{"Runtime.evaluate", "Network.getCookies", "Storage.getCookies", "Target.createTarget", "Browser.close", "Page.setDownloadBehavior", "Fetch.enable"} {
		if liveMethods[m] {
			t.Errorf("%s must not be reachable from live view", m)
		}
	}
}

func TestViewerIsSelfContained(t *testing.T) {
	if len(viewerHTML) == 0 {
		t.Fatal("viewer not embedded")
	}
	for _, bad := range []string{"http://", "https://", "<link", "src=\"/"} {
		if bytes.Contains(viewerHTML, []byte(bad)) {
			t.Errorf("viewer references an external resource: %s", bad)
		}
	}
}
func TestLiveOrigin(t *testing.T) {
	a := &API{cfg: config.Config{PublicURL: "https://Browsers.example.com:443/base", LiveOrigins: []string{"https://embed.example.com", "http://localhost:3000"}}}
	for origin, want := range map[string]bool{
		"":                                    true, // non-browser client
		"https://browsers.example.com":        true,
		"https://BROWSERS.example.com:443":    true,
		"https://embed.example.com":           true,
		"http://localhost:3000":               true,
		"http://browsers.example.com":         false, // scheme differs
		"https://browsers.example.com:8443":   false,
		"https://evil.example.com":            false,
		"https://embed.example.com.evil.test": false,
		"http://localhost:3001":               false,
		"null":                                false, // sandboxed iframe or file:
		"https://embed.example.com/path":      false,
	} {
		if got := a.liveOrigin(origin); got != want {
			t.Errorf("liveOrigin(%q) = %v, want %v", origin, got, want)
		}
	}
}

func TestLiveSocketRejectsForeignOrigin(t *testing.T) {
	a := &API{cfg: config.Config{PublicURL: "http://127.0.0.1:8080"}}
	m := http.NewServeMux()
	m.HandleFunc("GET /live/{id}/ws", a.liveSocket)
	r := httptest.NewRequest("GET", "/live/x/ws?signingKey=k&pageId=p", nil)
	for k, v := range map[string]string{"Origin": "https://evil.example.com", "Connection": "Upgrade", "Upgrade": "websocket",
		"Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="} {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "origin not allowed") {
		t.Fatalf("foreign origin: %d %s, want 403", w.Code, w.Body)
	}
}
