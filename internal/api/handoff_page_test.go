// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"regexp"
	"testing"
)

// TestHandoffPageHiddenElementsStayHidden guards the handoff page layout: an
// author display rule (such as "#gone { display:flex }") beats the browser's
// own [hidden] rule, so an element that starts hidden would still take a share
// of the page and squeeze the live view, unless the page restores [hidden].
func TestHandoffPageHiddenElementsStayHidden(t *testing.T) {
	page := string(handoffHTML)
	restored := regexp.MustCompile(`\[hidden\]\s*\{\s*display:\s*none\s*!important`).MatchString(page)
	for _, m := range regexp.MustCompile(`<\w+ id="([\w-]+)"[^>]*\shidden[\s>]`).FindAllStringSubmatch(page, -1) {
		styled := regexp.MustCompile(`(?m)^\s*(\w+)?#` + m[1] + `\s*\{[^}]*display:`).MatchString(page)
		if styled && !restored {
			t.Errorf("#%s starts hidden but has a display rule; add [hidden] { display:none !important; }", m[1])
		}
	}
}
