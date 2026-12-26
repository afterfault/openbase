// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"regexp"
	"strings"
	"testing"
)

// The live view's safe-action card shows what an approval sends (review of
// PR #30): every body field, the headers, warnings, what the preview left
// out, and the real timeout outcome instead of always "rejected".
func TestViewerActionCardShowsEverything(t *testing.T) {
	page := string(viewerHTML)
	start := strings.Index(page, "function card(a)")
	end := strings.Index(page, "async function poll(")
	if start < 0 || end < start {
		t.Fatal("no card() in viewer.html")
	}
	card := page[start:end]
	for _, want := range []string{"a.headers", "a.headersOmitted", "a.warnings", "body.fieldsOmitted", "body.trailingData", "body.text", "fields.slice(8)", `a.onTimeout === "approve"`, "a.shownDigest", "a.describing"} {
		if !strings.Contains(card, want) {
			t.Errorf("card() does not use %s", want)
		}
	}
	if regexp.MustCompile(`"Rejected automatically at " + new Date`).MatchString(card) && !strings.Contains(card, "Approved and sent automatically") {
		t.Error("card() always says the action is rejected at the timeout")
	}
}
