// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// live_view for a session this connection does not have is refused, as by
// the page tools. It used to start the local browser: a client that kept
// asking about a session that had ended started one per call.
func TestLocalLiveViewRefusesAnotherSession(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBASE_CHROME", exe) // any file: it never starts
	var spawns atomic.Int32
	l, err := newLocal(LocalOptions{Dir: t.TempDir(), Mode: ModeLocal, Spawn: func(string) error {
		spawns.Add(1)
		return errors.New("no daemon today")
	}})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(args string) string {
		t.Helper()
		res, err := l.handler("live_view")(t.Context(), &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{Name: "live_view", Arguments: json.RawMessage(args)}})
		if err != nil || !res.IsError {
			t.Fatalf("live_view %s: %+v, %v", args, res, err)
		}
		return contentText(res)
	}
	if got := ask(`{"sessionId":"0ffe988a-9ffc-47c6-9279-cb1b50db9ca9"}`); !strings.Contains(got, "is not on this machine") {
		t.Errorf("another session's id: %s", got)
	}
	if n := spawns.Load(); n != 0 {
		t.Errorf("another session's id started the local browser %d times", n)
	}
	// The connection's own session, named or not, still opens the browser.
	for _, args := range []string{"{}", `{"sessionId":"` + localSessionID + `"}`} {
		before := spawns.Load()
		ask(args)
		if spawns.Load() == before {
			t.Errorf("live_view %s did not try to open the browser", args)
		}
	}
}
