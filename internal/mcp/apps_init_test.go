// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// A client that draws views is told about the view in the instructions it
// gets at initialize; one that draws none is not.
func TestLocalInstructionsMentionTheView(t *testing.T) {
	for _, apps := range []bool{true, false} {
		l, err := newLocal(LocalOptions{Dir: t.TempDir(), Mode: ModeLocal})
		if err != nil {
			t.Fatal(err)
		}
		ct, st := sdk.NewInMemoryTransports()
		ss, err := l.srv.Connect(t.Context(), st, nil)
		if err != nil {
			t.Fatal(err)
		}
		opts := &sdk.ClientOptions{}
		if apps {
			opts.Capabilities = appsClientCaps()
		}
		cs, err := sdk.NewClient(&sdk.Implementation{Name: "t"}, opts).Connect(t.Context(), ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Contains(cs.InitializeResult().Instructions, "live view inside the conversation")
		_ = cs.Close()
		_ = ss.Close()
		if got != apps {
			t.Fatalf("client drawing views=%v: instructions mention the view=%v", apps, got)
		}
	}
}
