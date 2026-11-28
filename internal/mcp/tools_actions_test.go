// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// Review of PR #30: the MCP listing shows all that an approval sends and
// the real timeout outcome.
func TestActionTextShowsEverything(t *testing.T) {
	now := time.Now()
	exp := now.Add(time.Minute)
	a := contract.Action{ID: "act_000000000001", Status: contract.ActionPending, Method: "POST", URL: "https://shop.test/pay", Summary: "s",
		Headers:  []contract.ActionHeader{{Name: "Cookie", Value: "[redacted]"}, {Name: "X-HTTP-Method-Override", Value: "DELETE"}},
		Warnings: []string{"asks the site to treat it as DELETE (method override)"}, HeadersOmitted: 2,
		Body: &contract.ActionBody{Kind: "form", Bytes: 99, FieldsOmitted: 7, TrailingData: true, Fields: []contract.ActionField{
			{Name: "a1", Value: "1"}, {Name: "a2", Value: "2"}, {Name: "a3", Value: "3"}, {Name: "a4", Value: "4"}, {Name: "a5", Value: "5"},
			{Name: "a6", Value: "6"}, {Name: "a7", Value: "7"}, {Name: "a8", Value: "8"}, {Name: "amount", Value: "9000"}}},
		ExpiresAt: &exp, OnTimeout: "approve"}
	s := actionText(a, now)
	for _, want := range []string{"header X-HTTP-Method-Override: DELETE", "header Cookie: [redacted]", "2 more headers", "field amount = 9000",
		"7 more fields", "WARNING: it asks the site to treat it as DELETE", "did not decode", "APPROVED and sent automatically in 1m0s"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	a.OnTimeout = "reject"
	if s := actionText(a, now); !strings.Contains(s, "rejected automatically") || strings.Contains(s, "APPROVED") {
		t.Errorf("reject timeout:\n%s", s)
	}
}
