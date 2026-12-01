// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"net/http"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/store"
)

// An agent that exits ends its MCP session (DELETE /mcp), and the browser
// sessions it created are released with it instead of holding a slot until
// their idle timeout. A session it only chose with session_use keeps running.
func TestMCPEndReleasesStarted(t *testing.T) {
	f := newStack(t)
	other := f.create(t, f.key, `{"keepAlive":true}`)
	defer f.release(t, f.key, other.ID)

	c := sdk.NewClient(&sdk.Implementation{Name: "integration", Version: "1"}, nil)
	cs, err := c.Connect(t.Context(), &sdk.StreamableClientTransport{Endpoint: f.base + "/mcp", HTTPClient: &http.Client{Transport: keyHeader{f.key}}, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := agent{t, cs}
	created, _ := a.call("session_create", nil)
	m := sessionPattern.FindStringSubmatch(created)
	if m == nil {
		t.Fatalf("session_create: %s", created)
	}
	started := m[1]
	a.call("session_use", map[string]any{"sessionId": other.ID, "force": true})
	if err := cs.Close(); err != nil {
		t.Fatalf("closing the MCP session: %v", err)
	}

	status := func(id string) string {
		var b browser
		f.json(t.Context(), "GET", "/v1/sessions/"+id, f.key, "").expect(t, 200, &b)
		return b.Status
	}
	deadline := time.Now().Add(time.Minute)
	for status(started) != store.Completed {
		if time.Now().After(deadline) {
			t.Fatalf("the session the MCP connection created is still %s a minute after the connection ended", status(started))
		}
		time.Sleep(250 * time.Millisecond)
	}
	if s := status(other.ID); s != store.Running {
		t.Fatalf("the session the MCP connection only used is %s, want it still running", s)
	}
}
