// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package safeaction

import (
	"fmt"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// Text is one action as list_pending_actions and openbase b pending show it: everything the
// approver approves, headers (secrets masked) and body fields included, and
// what happens at the timeout.
func Text(a contract.Action, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s %s %s\n  %s\n", a.ID, a.Status, a.Method, a.URL, a.Summary)
	for _, w := range a.Warnings {
		fmt.Fprintf(&b, "  WARNING: it %s\n", w)
	}
	if a.Status == contract.ActionPending {
		for _, h := range a.Headers {
			fmt.Fprintf(&b, "  header %s: %s\n", h.Name, h.Value)
		}
		if a.HeadersOmitted > 0 {
			fmt.Fprintf(&b, "  %d more headers not shown\n", a.HeadersOmitted)
		}
		if x := a.Body; x != nil {
			fmt.Fprintf(&b, "  body: %s, %d bytes\n", x.Kind, x.Bytes)
			for _, f := range x.Fields {
				fmt.Fprintf(&b, "  field %s = %s\n", f.Name, f.Value)
			}
			if x.Text != "" {
				fmt.Fprintf(&b, "  text %q\n", x.Text)
			}
			if x.FieldsOmitted > 0 {
				fmt.Fprintf(&b, "  %d more fields not shown (preview limit)\n", x.FieldsOmitted)
			}
			if x.TrailingData {
				b.WriteString("  WARNING: the body has data the preview did not decode; the site may read more than shown\n")
			}
		}
	}
	if a.ExpiresAt != nil && a.Status == contract.ActionPending {
		what := "rejected"
		if a.OnTimeout == "approve" {
			what = "APPROVED and sent"
		}
		fmt.Fprintf(&b, "  %s automatically in %s unless decided\n", what, a.ExpiresAt.Sub(now).Round(time.Second))
	}
	if a.Status != contract.ActionPending && a.DecidedBy != "" {
		fmt.Fprintf(&b, "  decided by %s%s\n", a.DecidedBy, reasonText(a.Reason))
	}
	return b.String()
}

func reasonText(r string) string {
	if r == "" {
		return ""
	}
	return ": " + r
}
