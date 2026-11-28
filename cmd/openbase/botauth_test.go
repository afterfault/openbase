// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestBotAuthArgs(t *testing.T) {
	for _, args := range [][]string{{"-WuDjRqHD2Yu"}, {"--", "-WuDjRqHD2Yu"}} {
		if id, err := revokeArg(args); err != nil || id != "-WuDjRqHD2Yu" {
			t.Errorf("%v: %q, %v", args, id, err)
		}
	}
	for _, args := range [][]string{nil, {""}, {"a", "b"}, {"--"}} {
		if _, err := revokeArg(args); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	// Usage errors come before any API call, so no client is needed.
	t.Setenv("OPENBASE_HOME", t.TempDir())
	t.Setenv("OPENBASE_URL", "")
	t.Setenv("OPENBASE_API_KEY", "")
	for _, args := range [][]string{
		{"keys"}, {"keys", "bogus"}, {"keys", "list", "extra"}, {"keys", "list", "--activate-after", "1s"},
		{"keys", "create", "--overlap", "1h"}, {"keys", "revoke"},
		{"settings", "set", "--hosts", "a.test"}, {"settings", "set", "--agent", "https://a.example"},
		{"settings", "set", "--agent", "https://a.example", "--hosts", "a.test", "--all"}, {"settings", "get", "--all"},
		{"settings", "bogus"}, {"other", "x"},
	} {
		err := botAuthCommand(context.Background(), args, io.Discard)
		if err == nil || !strings.HasPrefix(err.Error(), "usage: openbase botauth") {
			t.Errorf("%v: %v, want the usage", args, err)
		}
	}
}
