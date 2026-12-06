// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"errors"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/afterfault/openbase/internal/store"
)

// TestBrowseToolsAreBoundedOrWaitByDesign: every tool the browse profile
// lists either has a page deadline (stuckAfter) or is a known tool that
// waits by design. A new browse tool must be sorted into one of the two.
func TestBrowseToolsAreBoundedOrWaitByDesign(t *testing.T) {
	waits := map[string]string{
		"session_create":  "may wait for a free slot on the server",
		"session_release": "never acts on a page",
		"wait_for_human":  "bounded by its timeoutSeconds",
		"handoff":         "never acts on a page",
		"upload_file":     "copies files, which can be large",
		"downloads":       "reads the server's store, not the page",
	}
	for tool := range BrowseTools {
		_, bounded := stuckAfter[tool]
		if !bounded && waits[tool] == "" {
			t.Errorf("browse tool %s has no page deadline and is not a known waiting tool", tool)
		}
		if bounded && waits[tool] != "" {
			t.Errorf("%s has a page deadline and is also listed as waiting by design", tool)
		}
	}
}

func TestFindDownloadOnlyInThisSession(t *testing.T) {
	list := []store.Download{{ID: "d1", Filename: "a.csv"}, {ID: "d2", Filename: "b.txt"}}
	if d, err := findDownload(list, "d2"); err != nil || d.Filename != "b.txt" {
		t.Fatalf("d2: %+v %v", d, err)
	}
	// Another session's download id (or a made-up one) is not in the list.
	for _, id := range []string{"d3", "", "d1 ", "D1"} {
		if _, err := findDownload(list, id); err == nil || !strings.Contains(err.Error(), "call downloads to list them") {
			t.Errorf("%q: %v", id, err)
		}
	}
}

func TestDownloadTextReadsOnlySmallText(t *testing.T) {
	d := store.Download{ID: "d1", Filename: "codes.csv", MimeType: "text/csv"}
	res, err := downloadText(d, strings.NewReader("code,ok\nAB12,yes\n"))
	if err != nil || !strings.Contains(res.text, "AB12,yes") || !strings.HasPrefix(res.text, "d1 \"codes.csv\"") {
		t.Fatalf("csv: %q %v", res.text, err)
	}
	cases := map[string]string{
		"binary":  "PK\x03\x04\x00\x00zip",
		"latin1":  "caf\xe9",
		"toolong": strings.Repeat("a", downloadReadMax+1),
	}
	for name, body := range cases {
		if _, err := downloadText(d, strings.NewReader(body)); err == nil {
			t.Errorf("%s: read as text", name)
		}
	}
	if res, err := downloadText(d, strings.NewReader(strings.Repeat("a", downloadReadMax))); err != nil || len(res.text) < downloadReadMax {
		t.Fatalf("a file of exactly the limit: %v", err)
	}
	if _, err := downloadText(d, iotest.ErrReader(errors.New("blob gone"))); err == nil || !strings.Contains(err.Error(), "blob gone") {
		t.Fatalf("read error: %v", err)
	}
}
