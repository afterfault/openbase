// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"errors"
	"strings"
	"testing"
)

func TestSearchQueryLength(t *testing.T) {
	for _, tc := range []struct {
		name  string
		query string
		ok    bool
	}{
		{"1000 characters", strings.Repeat("a", 1000), true},
		{"1001 characters", strings.Repeat("a", 1001), false},
		{"1000 Devanagari characters", strings.Repeat("अ", 1000), true},
		{"1001 Devanagari characters", strings.Repeat("अ", 1001), false},
		{"one character", "a", true},
		{"empty", "", false},
		{"only space", "   ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, err := searchQuery(tc.query)
			if tc.ok {
				if err != nil || q != strings.TrimSpace(tc.query) {
					t.Fatalf("searchQuery: %q, %v", q, err)
				}
				return
			}
			var p problem
			if !errors.As(err, &p) || p.code != 400 || p.message != "query must be 1 to 1000 characters" {
				t.Fatalf("want a 400 naming the limit, got %#v", err)
			}
		})
	}
}
