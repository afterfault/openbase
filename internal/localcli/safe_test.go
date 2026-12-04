// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package localcli

import (
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/localsafe"
)

func TestSafeCommandsWithNothingHeld(t *testing.T) {
	h := &Host{holds: localsafe.NewRegistry(t.TempDir())}
	now := time.Now()
	ctx := t.Context()
	res, err := h.safe(ctx, []string{"pending"}, "", now)
	if err != nil || !strings.Contains(res.text, "Nothing is waiting") {
		t.Fatalf("pending: %q %v", res.text, err)
	}
	if res, err = h.safe(ctx, []string{"pending", "--all"}, "", now); err != nil || !strings.Contains(res.text, "No requests held") {
		t.Fatalf("pending --all: %q %v", res.text, err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"approve"}, "usage: openbase b approve <id>"},
		{[]string{"reject", "a", "b"}, "usage: openbase b reject <id>"},
		{[]string{"approve", "act_000000000000"}, "no held request"},
		{[]string{"pending", "--reason", "x"}, "--reason"},
		{[]string{"reject", "act_1", "--reason", strings.Repeat("x", 501)}, "at most 500"},
	} {
		if _, err := h.safe(ctx, c.args, "", now); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.args, err, c.want)
		}
	}
	if !hostCommand("approve") || !hostCommand("pending") || !hostCommand("reject") {
		t.Fatal("the safe commands need no session")
	}
}
