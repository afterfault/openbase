// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const localFileMark = "local-file-content-4711"

// localFileSite writes a file and serves a page that tries each way a page
// has to open it.
func localFileSite(t *testing.T) (file string, site *httptest.Server) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "private.txt")
	if err := os.WriteFile(p, []byte(localFileMark), 0o600); err != nil {
		t.Fatal(err)
	}
	file = "file://" + p
	site = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			w.Header().Set("Location", file)
			w.WriteHeader(http.StatusFound)
			return
		case "/refresh":
			w.Header().Set("Refresh", "0;url="+file)
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, `<title>Site</title><a id="link" href="%s">open</a><a id="blank" target="_blank" href="%s">open in a tab</a><iframe src="%s"></iframe>`, file, file, file)
	}))
	t.Cleanup(site.Close)
	return file, site
}

// In local mode the MCP tools open no local file, however its URL is
// written, and a page cannot open one either.
func TestLocalMCPRefusesLocalFiles(t *testing.T) {
	e := newLocalEnv(t)
	file, site := localFileSite(t)
	path := strings.TrimPrefix(file, "file://")
	a, _ := e.start()
	unread := func(what, out string) {
		t.Helper()
		snap, _ := a.call("snapshot", nil)
		tabs, _ := a.call("tabs", map[string]any{"action": "list"})
		text, _ := a.call("extract", map[string]any{"mode": "full", "format": "text"})
		if all := out + snap + tabs + text; strings.Contains(all, localFileMark) || strings.Contains(tabs, " "+file) {
			t.Fatalf("%s opened the file:\n%s", what, all)
		}
	}
	for _, u := range []string{file, "FILE:" + path, " \tfi\nle://" + path, "file://localhost" + path, "view-source:" + file, "view-source: View-Source:" + file, "filesystem:" + file, `C:\Users\a\private.txt`} {
		for tool, args := range map[string]map[string]any{"navigate": {"url": u}, "tabs": {"action": "open", "url": u}, "handoff": {"url": u, "timeoutSeconds": 5}} {
			out, res := a.call(tool, args)
			if !res.IsError || !strings.Contains(out, "OPENBASE_LOCAL_FILES") {
				t.Errorf("%s %q was not refused: %s", tool, u, out)
			}
			unread(tool+" "+u, out)
		}
	}
	for _, p := range []string{"/redirect", "/refresh"} {
		out, _ := a.call("navigate", map[string]any{"url": site.URL + p})
		unread(p, out)
	}
	for _, sel := range []string{"#link", "#blank"} {
		a.ok("navigate", map[string]any{"url": site.URL + "/"})
		out, _ := a.call("click", map[string]any{"selector": sel})
		unread("a click on "+sel, out)
	}
	for _, js := range []string{"location.href = %q", "void window.open(%q)", "fetch(%q).then(r => r.text()).catch(String)"} {
		a.ok("navigate", map[string]any{"url": site.URL + "/"})
		out, _ := a.call("evaluate", map[string]any{"expression": fmt.Sprintf(js, file)})
		unread(js, out)
	}
	// Web pages still open.
	if out := a.ok("navigate", map[string]any{"url": site.URL + "/?next=" + file}); !strings.Contains(out, "Site") {
		t.Fatalf("a page with a file: URL in its query: %s", out)
	}
}

// OPENBASE_LOCAL_FILES=true opens them, and any value but true or false is
// an error.
func TestLocalMCPLocalFilesAllowed(t *testing.T) {
	e := newLocalEnv(t)
	file, _ := localFileSite(t)
	a, _ := e.start("OPENBASE_LOCAL_FILES=true")
	if out := a.ok("navigate", map[string]any{"url": file}); !strings.Contains(out, localFileMark) {
		t.Fatalf("navigate with OPENBASE_LOCAL_FILES=true: %s", out)
	}
	t.Setenv("OPENBASE_LOCAL_FILES", "yes")
	if _, err := localFilesSetting(); err == nil {
		t.Fatal("OPENBASE_LOCAL_FILES=yes was accepted")
	}
}
