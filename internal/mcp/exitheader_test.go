// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"net/http"
	"net/http/httptest"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The bridge sends its default exit on every request, so the sessions the
// server starts by itself (navigate with no session) use the home exit too.
func TestBridgeSendsDefaultExit(t *testing.T) {
	for _, exit := range []string{"home", ""} {
		got := make(chan string, 1)
		hs := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got <- r.Header.Get(ExitHeader)
		}))
		c := &http.Client{Transport: keyTransport{key: "k", base: http.DefaultTransport, exit: exit}}
		res, err := c.Get(hs.URL)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close() //nolint:errcheck,gosec // test
		hs.Close()
		if h := <-got; h != exit {
			t.Fatalf("exit %q: header %q", exit, h)
		}
	}
}

func TestDefaultExitFromHeader(t *testing.T) {
	h := http.Header{}
	h.Set(ExitHeader, " home ")
	k := &call{req: &sdk.CallToolRequest{Extra: &sdk.RequestExtra{Header: h}}}
	if got := k.defaultExit(); got != "home" {
		t.Fatalf("defaultExit = %q, want home", got)
	}
	for _, k := range []*call{{}, {req: &sdk.CallToolRequest{}}, {req: &sdk.CallToolRequest{Extra: &sdk.RequestExtra{}}}} {
		if got := k.defaultExit(); got != "" {
			t.Fatalf("no header: defaultExit = %q", got)
		}
	}
}
