// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func personResult(text string) *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}
}

func withScreen(t *testing.T) *[]string {
	t.Helper()
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		t.Setenv("DISPLAY", ":0")
	}
	t.Setenv("OPENBASE_OPEN_LINKS", "")
	var opened []string
	old := openLink
	openLink = func(_ context.Context, u string) error { opened = append(opened, u); return nil }
	t.Cleanup(func() { openLink = old })
	return &opened
}

func TestPersonLinkRewritesALoopbackLinkToTheBridgeAddress(t *testing.T) {
	opened := withScreen(t)
	res := personResult("http://127.0.0.1:8080/handoff/abc?token=t\n\nShow the person the link above in your reply.")
	personLink(t.Context(), "http://127.0.0.1:20000", "handoff", res)
	text := res.Content[0].(*sdk.TextContent).Text
	if !strings.HasPrefix(text, "http://127.0.0.1:20000/handoff/abc?token=t\n") {
		t.Fatalf("link not rewritten: %q", text)
	}
	if len(*opened) != 1 || (*opened)[0] != "http://127.0.0.1:20000/handoff/abc?token=t" {
		t.Fatalf("opened %v", *opened)
	}
	if len(res.Content) != 2 || !strings.Contains(res.Content[1].(*sdk.TextContent).Text, "Still show it in your reply") {
		t.Fatalf("no note that the link is open: %+v", res.Content)
	}
}

func TestPersonLinkKeepsAPublicLink(t *testing.T) {
	opened := withScreen(t)
	res := personResult("https://browsers.example.com/handoff/abc?token=t\nmore")
	personLink(t.Context(), "http://127.0.0.1:20000", "handoff", res)
	if got := res.Content[0].(*sdk.TextContent).Text; got != "https://browsers.example.com/handoff/abc?token=t\nmore" {
		t.Fatalf("public link changed: %q", got)
	}
	if len(*opened) != 1 || (*opened)[0] != "https://browsers.example.com/handoff/abc?token=t" {
		t.Fatalf("opened %v", *opened)
	}
}

func TestPersonLinkKeepsTheBridgeBasePath(t *testing.T) {
	withScreen(t)
	res := personResult("http://localhost:8080/handoff/abc?token=t\n")
	personLink(t.Context(), "https://proxy.example.com/openbase/", "account_connect", res)
	if got := res.Content[0].(*sdk.TextContent).Text; !strings.HasPrefix(got, "https://proxy.example.com/openbase/handoff/abc?token=t\n") {
		t.Fatalf("got %q", got)
	}
}

func TestPersonLinkOpensNothingElse(t *testing.T) {
	opened := withScreen(t)
	for name, res := range map[string]*sdk.CallToolResult{
		"navigate":   personResult("https://example.com/\nok"),
		"handoff":    personResult("Opened the page in a window on this screen"),
		"handoff ":   personResult("javascript:alert(1)\n"),
		"handoff  ":  personResult("file:///etc/passwd\n"),
		"handoff   ": personResult("https://example.com/a b\n"),
	} {
		personLink(t.Context(), "http://127.0.0.1:20000", strings.TrimSpace(name), res)
	}
	errRes := personResult("http://127.0.0.1:8080/handoff/x\n")
	errRes.IsError = true
	personLink(t.Context(), "http://127.0.0.1:20000", "handoff", errRes)
	if len(*opened) != 0 {
		t.Fatalf("opened %v", *opened)
	}
}

func TestPersonLinkOptOutAndNoScreen(t *testing.T) {
	opened := withScreen(t)
	t.Setenv("OPENBASE_OPEN_LINKS", "off")
	res := personResult("http://127.0.0.1:8080/handoff/abc?token=t\n")
	personLink(t.Context(), "http://127.0.0.1:20000", "handoff", res)
	if len(*opened) != 0 {
		t.Fatalf("opened with OPENBASE_OPEN_LINKS=off: %v", *opened)
	}
	if !strings.HasPrefix(res.Content[0].(*sdk.TextContent).Text, "http://127.0.0.1:20000/") {
		t.Fatal("the rewrite does not depend on opening")
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return
	}
	t.Setenv("OPENBASE_OPEN_LINKS", "")
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	personLink(t.Context(), "http://127.0.0.1:20000", "handoff", personResult("https://example.com/handoff/x\n"))
	if len(*opened) != 0 {
		t.Fatalf("opened on a machine with no screen: %v", *opened)
	}
}

func TestHandoffResultLeadsWithTheLink(t *testing.T) {
	next := handoffNext("0b1c2d3e-0000-4000-8000-000000000000", true, time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC))
	for _, want := range []string{"Show the person the link above in your reply", "control the browser until 2026-12-13T12:00:00Z", "wait_for_human handoffId=0b1c2d3e-0000-4000-8000-000000000000", "handoff 0b1c2d3e-0000-4000-8000-000000000000"} {
		if !strings.Contains(next, want) {
			t.Errorf("missing %q in %q", want, next)
		}
	}
}
