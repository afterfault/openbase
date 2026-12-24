// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"regexp"
	"testing"
)

// The core profile is what `openbase mcp` serves by default. A client that
// reads about a tool it was not given looks for it or calls it in vain.
func TestInstructionsNameListedTools(t *testing.T) {
	for name, text := range map[string]string{"local": localInstructions, "browse": browseInstructions} {
		for tool := range BrowseTools {
			if !CoreTools[tool] && regexp.MustCompile(`\b`+tool+`\b`).MatchString(text) {
				t.Errorf("the %s instructions name %s, which the core profile does not list", name, tool)
			}
		}
	}
}
