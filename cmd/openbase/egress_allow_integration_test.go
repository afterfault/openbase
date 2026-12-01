// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/config"
)

// TestEgressAllowOnSessionNetwork: OPENBASE_EGRESS_ALLOW opens a container on
// the session network itself (a staging app, a test fixture). A session on a
// network of its own still reaches it, by name and by address, from its
// browser and from inside the sandbox; a container on the same network that
// is not allowed, and another session, stay out of reach.
func TestEgressAllowOnSessionNetwork(t *testing.T) {
	fnImage := config.IntegrationFunctionImage()
	command(t, "image", "inspect", "--format", "{{.Id}}", fnImage)
	network := "openbase-allow-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=allow", network)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", network).Run() })
	site := func(name string) string {
		t.Helper()
		id := command(t, "run", "-d", "--name", "openbase-allow-"+name+"-"+uuid.NewString()[:8], "--label", "openbase.network="+network,
			"--network", network, "--network-alias", name+".test", "--read-only", "--cap-drop", "ALL", "--user", "10001:10001", "--memory", "64m",
			"--entrypoint", "node", fnImage, "-e", `require("http").createServer((q, s) => { s.setHeader("content-type", "text/html"); s.end("<title>site `+name+`</title><h1>site `+name+`</h1>") }).listen(8000)`)
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })
		ip := dockerIP(t, id)
		waitHTTP(t, "http://"+ip+":8000/", 30*time.Second)
		return ip
	}
	allowed, other := site("allowed"), site("other")
	t.Setenv("OPENBASE_EGRESS_ALLOW", allowed+"/32")
	f := newStackOn(t, network)

	a := f.create(t, f.key, `{"keepAlive":true}`)
	defer f.release(t, f.key, a.ID)
	b := f.create(t, f.key, `{"keepAlive":true}`)
	defer f.release(t, f.key, b.ID)
	sa, sb := inspectSandbox(t, a.ID), inspectSandbox(t, b.ID)
	if sa.network == network || sa.network == sb.network {
		t.Fatalf("sessions do not run on networks of their own: %s, %s", sa.network, sb.network)
	}

	t.Run("inside the sandbox", func(t *testing.T) {
		if out := inside(t, sa, "getent hosts allowed.test || true"); !strings.HasPrefix(out, allowed+" ") {
			t.Fatalf("allowed.test resolves to %q in the sandbox, want %s", out, allowed)
		}
		probe := []string{allowed + ":8000", other + ":8000"}
		for _, ip := range sb.addrs {
			probe = append(probe, ip+":9223")
		}
		got := reachable(t, sa, probe)
		if !got[allowed+":8000"] {
			t.Fatalf("the sandbox cannot reach the allowed address %s", allowed)
		}
		for _, addr := range probe[1:] {
			if got[addr] {
				t.Errorf("the sandbox reached %s, which is not allowed", addr)
			}
		}
	})

	t.Run("from the browser", func(t *testing.T) {
		c := dial(t, a.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		s := openPage(t, c)
		if _, msg := cdpTry(t, c, 3, "Page.navigate", map[string]any{"url": "http://allowed.test:8000/"}, s); msg != "" {
			t.Fatal(msg)
		}
		title := `new Promise((done) => { const end = Date.now() + 10000; const tick = () => document.title || Date.now() > end ? done(document.title) : setTimeout(tick, 50); tick() })`
		if got := evaluate(t, c, 4, s, title); got != "site allowed" {
			t.Fatalf("http://allowed.test:8000/ shows %q, want the allowed site", got)
		}
		_, _ = cdpTry(t, c, 5, "Page.navigate", map[string]any{"url": "http://" + other + ":8000/"}, s)
		time.Sleep(2 * time.Second)
		if got := evaluate(t, c, 6, s, "document.title + ' ' + (document.body ? document.body.innerText : '')"); strings.Contains(got, "site other") {
			t.Fatalf("the browser loaded %s, which is not allowed: %q", other, got)
		}
	})
}
