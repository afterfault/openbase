// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package session

import (
	"context"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/webhook"
)

type sink struct{ types []string }

func (s *sink) Emit(_ context.Context, _, eventType string, _ any) {
	s.types = append(s.types, eventType)
}

func TestActionStoredEvents(t *testing.T) {
	if webhook.Normalize(EventActionHeld) != EventActionHeld || webhook.Normalize(EventActionDecided) != EventActionDecided {
		t.Fatal("webhook endpoints cannot subscribe to the safe-action events")
	}
	for _, tc := range []struct {
		before, after string
		want          string
	}{
		{"", contract.ActionPending, EventActionHeld},
		{contract.ActionPending, contract.ActionPending, ""}, // a repeated report
		{contract.ActionPending, contract.ActionApproved, EventActionDecided},
		{"", contract.ActionBlocked, EventActionDecided},  // blocked at once, never pending
		{"", contract.ActionRejected, EventActionDecided}, // the decided report arrived first
		{contract.ActionApproved, contract.ActionApproved, ""},
		{contract.ActionApproved, contract.ActionGone, ""}, // decided records never change again
	} {
		e := &sink{}
		s := &Service{ctx: context.Background()}
		s.SetEvents(e)
		s.ActionStored("p", tc.before, tc.after, contract.Action{ID: "act_000000000001", Status: tc.after})
		got := ""
		if len(e.types) == 1 {
			got = e.types[0]
		}
		if len(e.types) > 1 || got != tc.want {
			t.Errorf("%q -> %q: events %v, want %q", tc.before, tc.after, e.types, tc.want)
		}
	}
}
