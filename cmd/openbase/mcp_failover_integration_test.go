// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMCPReplicaKilled runs an MCP client through a load balancer in front of
// two control planes. The replica serving it is killed with SIGKILL; the
// balancer sends the client's next requests to the other one, which carries
// on with the same MCP session: the same current browser session and page,
// the same eval run with every step recorded, and no new initialize.
func TestMCPReplicaKilled(t *testing.T) {
	t.Setenv("OPENBASE_REPLICA_LEASE", "5s")
	t.Setenv("OPENBASE_REPLICA_ID", "replica-a")
	a := newStackOn(t, "openbase-mcpkill-"+uuid.NewString()[:8])
	b, kill := processReplica(t, a, "replica-b")
	// The balancer sends everything to b until b dies.

	var backend atomic.Pointer[url.URL]
	use := func(base string) {
		u, err := url.Parse(base)
		if err != nil {
			t.Fatal(err)
		}
		backend.Store(u)
	}
	use(b.base)
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(backend.Load())
			r.Out.Host = r.In.Host
		},
		FlushInterval: -1,
	}
	// inits counts initialize requests, the ones that open an MCP session.
	var inits atomic.Int32
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if bytes.Contains(body, []byte(`"method":"initialize"`)) {
				inits.Add(1)
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		proxy.ServeHTTP(w, r)
	}))
	defer front.Close()

	c := sdk.NewClient(&sdk.Implementation{Name: "failover", Version: "1"}, nil)
	cs, err := c.Connect(t.Context(), &sdk.StreamableClientTransport{Endpoint: front.URL + "/mcp", HTTPClient: &http.Client{Transport: keyHeader{a.key}}, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	ag := agent{t, cs}
	mcpID := cs.ID()
	if mcpID == "" {
		t.Fatal("the server issued no Mcp-Session-Id")
	}

	run, _ := ag.call("run_start", map[string]any{"task": "survive a replica crash"})
	runID := strings.Fields(run)[1]
	created, _ := ag.call("session_create", nil)
	sessionID := strings.Fields(created)[1]
	ag.call("navigate", map[string]any{"url": "data:text/html,<title>kept over MCP</title><h1>before the crash</h1>"})
	// Another client's session, which this client chooses to use (force):
	// the sessions it owns are stored with the rest of its state.
	other := connectHTTP(t, a, a.key)
	theirs, _ := other.call("session_create", nil)
	otherID := strings.Fields(theirs)[1]
	ag.call("session_use", map[string]any{"sessionId": otherID, "force": true})
	ag.call("session_use", map[string]any{"sessionId": sessionID})

	kill()
	use(a.base)
	start := time.Now()
	// The next calls name no session: the current one comes from the stored
	// MCP session state, which replica a reads.
	snap, _ := ag.call("snapshot", nil)
	if !strings.Contains(snap, "before the crash") {
		t.Fatalf("snapshot after the kill does not show the page:\n%s", snap)
	}
	t.Logf("first call after SIGKILL served by replica a in %s", time.Since(start).Round(time.Millisecond))
	// Replica a knows who the client is (its key and owner label) and that
	// it chose the other client's session: neither needs force.
	if list, _ := ag.call("sessions_list", nil); !strings.Contains(list, sessionID) || !strings.Contains(list, otherID) {
		t.Fatalf("sessions_list after the kill misses the client's sessions:\n%s", list)
	}
	if out, _ := ag.call("session_use", map[string]any{"sessionId": otherID}); !strings.Contains(out, "now current (started by integration #") {
		t.Fatalf("session_use of the chosen session after the kill: %s", out)
	}
	ag.call("session_use", map[string]any{"sessionId": sessionID})
	info, _ := ag.call("run_info", nil)
	if !strings.Contains(info, runID) || !strings.Contains(info, "running") {
		t.Fatalf("run after the kill: %s (want run %s, running)", info, runID)
	}
	ag.call("navigate", map[string]any{"url": "data:text/html,<title>after</title><h1>after the crash</h1>"})
	ended, _ := ag.call("run_end", map[string]any{"status": "passed"})
	// Run bookkeeping is not recorded: session_create, navigate and two
	// session_use on replica b; snapshot, sessions_list, two session_use and
	// navigate on replica a.
	if !strings.Contains(ended, runID+" passed with 9 step(s)") {
		t.Fatalf("run_end: %s", ended)
	}
	if cs.ID() != mcpID || inits.Load() != 1 {
		t.Fatalf("the client initialized %d times (session %s, then %s), want once", inits.Load(), mcpID, cs.ID())
	}
	if m, err := a.db.TouchMCPSession(t.Context(), a.project, mcpID); err != nil || m.Session != sessionID {
		t.Fatalf("stored MCP session %s: %+v, %v", mcpID, m, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for _, id := range []string{sessionID, otherID} {
		a.json(ctx, "POST", "/v1/sessions/"+id, a.key, `{"status":"REQUEST_RELEASE"}`).expect(t, 200, nil)
	}
}
