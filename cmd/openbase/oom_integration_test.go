// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/store"
)

var oomKills = regexp.MustCompile(`oom_kill ([0-9]+)`)

// A page that runs out of memory costs its tab, not the session: the kernel
// kills the tab's renderer, Chromium lives on, and the agent's next call
// works in the same session.
func TestTabOutOfMemoryKeepsSession(t *testing.T) {
	f := newStack(t)
	a := connectHTTP(t, f, f.key)
	created, _ := a.call("session_create", nil)
	sid := sessionPattern.FindStringSubmatch(created)[1]
	defer f.release(t, f.key, sid)

	// Before any page runs out of memory: the kernel would take every
	// renderer and utility process before anything the session needs
	// (oomorder_test.go). The probe skips its own shell.
	_, _ = a.call("navigate", map[string]any{"url": "data:text/html,<title>first</title>"})
	table, err := exec.Command("docker", "exec", "openbase-session-"+sid, "bash", "-c",
		`for d in /proc/[0-9]*; do [ "${d#/proc/}" = "$$" ] && continue; a=$(cat "$d/oom_score_adj" 2>/dev/null) || continue; c=$(tr '\0' ' ' < "$d/cmdline" 2>/dev/null); [ -n "$c" ] && echo "$a $c"; done`).CombinedOutput()
	if err != nil {
		t.Fatalf("reading the sandbox's processes: %v %s", err, table)
	}
	if p := oomOrderProblem(string(table)); p != "" {
		t.Fatalf("%s\n%s", p, table)
	}

	hog := "data:text/html,<title>hog</title><script>const a=[];setInterval(()=>{for(let i=0;i<8;i++)a.push(new Float64Array(1<<20).fill(Math.random()))},20)</script>"
	_, _ = a.cs.CallTool(t.Context(), &sdk.CallToolParams{Name: "navigate", Arguments: map[string]any{"url": hog}})

	status := func() string {
		var b browser
		f.json(t.Context(), "GET", "/v1/sessions/"+sid, f.key, "").expect(t, 200, &b)
		return b.Status
	}
	deadline := time.Now().Add(90 * time.Second)
	for {
		out, err := exec.Command("docker", "exec", "openbase-session-"+sid, "cat", "/sys/fs/cgroup/memory.events").CombinedOutput()
		if err != nil {
			t.Fatalf("the sandbox is gone (session %s): %v %s", status(), err, out)
		}
		if m := oomKills.FindSubmatch(out); m != nil {
			if n, _ := strconv.Atoi(string(m[1])); n > 0 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the page never ran the sandbox out of memory")
		}
		time.Sleep(250 * time.Millisecond)
	}
	// The lifecycle hears the oom event within a moment.
	time.Sleep(3 * time.Second)
	if s := status(); s != store.Running {
		t.Fatalf("after a tab ran out of memory the session is %s, want RUNNING", s)
	}
	out, _ := a.call("navigate", map[string]any{"url": "data:text/html,<title>after</title><h1>Still here</h1>"})
	// The navigate replaces the tab's page: reloading the page that ran out
	// of memory first would crash the tab again during the call.
	if strings.Contains(out, "reloaded "+hog) {
		t.Fatalf("navigate reloaded the page it replaces: %s", out)
	}
	if snap, _ := a.call("snapshot", nil); !strings.Contains(snap, "Still here") {
		t.Fatalf("the session does not browse after the out-of-memory tab: %s / %s", out, snap)
	}
}
