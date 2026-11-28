// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/config"
)

const replicaSource = `import { defineFn } from "@browserbasehq/sdk-functions";

defineFn("hang", async () => { await new Promise(() => setInterval(() => {}, 1000)); });
`

// TestReplicaLeases runs two control-plane processes on one database. When
// one dies, the other fails the dead replica's function work only once its
// lease has lapsed, and leaves its own running work and containers alone.
func TestReplicaLeases(t *testing.T) {
	fnImage := config.IntegrationFunctionImage()
	command(t, "image", "inspect", "--format", "{{.Id}}", fnImage)
	for k, v := range map[string]string{
		"OPENBASE_FUNCTIONS_ENABLED": "true", "OPENBASE_FUNCTION_IMAGE": fnImage, "OPENBASE_FUNCTION_MEMORY": "256m",
		"OPENBASE_FUNCTION_MAX_DURATION": "90s", "OPENBASE_FUNCTION_LEASE": "3s", "OPENBASE_SEARCH_URL": "",
	} {
		t.Setenv(k, v)
	}
	a := newStackOn(t, "openbase-p4-rep-"+uuid.NewString()[:8])

	// Replica b is a separate process: the same binary and settings, its
	// own listen address.
	bin := filepath.Join(t.TempDir(), "openbase")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "./cmd/openbase")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	lc := net.ListenConfig{}
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	// Its internal listener (agent downloads) needs its own port on the
	// session bridge's gateway.
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", a.network)
	if ln, err = lc.Listen(t.Context(), "tcp", net.JoinHostPort(gw, "0")); err != nil {
		t.Fatal(err)
	}
	internal := ln.Addr().String()
	_ = ln.Close()
	logs := &syncWriter{w: &bytes.Buffer{}}
	proc := exec.Command(bin, "serve")
	// Two processes on one host need distinct replica IDs (the default is
	// the host name).
	proc.Env = append(os.Environ(), "OPENBASE_REPLICA_ID=replica-b", "OPENBASE_LISTEN_ADDR="+addr, "OPENBASE_PUBLIC_URL=http://"+addr, "OPENBASE_INTERNAL_LISTEN_ADDR="+internal)
	proc.Stdout, proc.Stderr = logs, logs
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	var waitErr error
	exited := make(chan struct{})
	go func() { waitErr = proc.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = proc.Process.Kill()
		<-exited
		if t.Failed() {
			t.Logf("replica b output:\n%s", logs.String())
		}
	})
	b := *a
	b.base = "http://" + addr
	deadline := time.Now().Add(40 * time.Second)
	for {
		resp, err := http.Get(b.base + "/readyz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		select {
		case <-exited:
			t.Fatalf("replica b exited: %v\n%s", waitErr, logs.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("replica b is not ready:\n%s", logs.String())
		}
		time.Sleep(200 * time.Millisecond)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.ts"), []byte(replicaSource), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBASE_URL", a.base)
	t.Setenv("OPENBASE_API_KEY", a.key)
	var out bytes.Buffer
	if err := run(t.Context(), []string{"functions", "deploy", "--dir", dir, "--entrypoint", "index.ts"}, &out); err != nil {
		t.Fatalf("deploy: %v (%s)", err, out.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	fn, _, _ := strings.Cut(lines[len(lines)-1], "\t")

	start := func(s *stack) invocation {
		t.Helper()
		var inv invocation
		s.json(t.Context(), "POST", "/v1/functions/"+fn+"/invoke", s.key, "{}").expect(t, 202, &inv)
		for wait := time.Now().Add(60 * time.Second); inv.Status != "RUNNING"; {
			if inv.Status != "PENDING" || time.Now().After(wait) {
				t.Fatalf("invocation = %+v", inv)
			}
			time.Sleep(300 * time.Millisecond)
			s.json(t.Context(), "GET", "/v1/functions/invocations/"+inv.ID, s.key, "").expect(t, 200, &inv)
		}
		return inv
	}
	status := func(inv invocation) invocation {
		t.Helper()
		var got invocation
		a.json(t.Context(), "GET", "/v1/functions/invocations/"+inv.ID, a.key, "").expect(t, 200, &got)
		return got
	}
	jobs := func() map[string]string {
		t.Helper()
		// One ps call: a container removed between a ps and an inspect would
		// fail the inspect, and removal is what this test waits for.
		rows := command(t, "ps", "--filter", "label=openbase.network="+a.network, "--filter", "label=openbase.job",
			"--format", "{{.Label \"openbase.job\"}} {{.Label \"openbase.job_owner\"}}")
		out := map[string]string{}
		for _, row := range strings.Split(rows, "\n") {
			if l := strings.Fields(row); len(l) == 2 {
				out[l[0]] = l[1]
			}
		}
		return out
	}
	onA, onB := start(a), start(&b)
	// RUNNING comes before the job container: the session starts first.
	var ownerA, ownerB string
	for wait := time.Now().Add(60 * time.Second); ownerA == "" || ownerB == ""; {
		running := jobs()
		ownerA, ownerB = running["invoke-"+onA.ID], running["invoke-"+onB.ID]
		if time.Now().After(wait) {
			t.Fatalf("job containers and owners = %v", running)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if ownerA == ownerB {
		t.Fatalf("both replicas label their containers %q", ownerA)
	}

	// Kill replica b outright: no shutdown, no hand-back.
	if err := proc.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if <-exited; waitErr == nil {
		t.Fatal("replica b exited cleanly after SIGKILL")
	}
	killed := time.Now()
	if got := status(onB); got.Status != "RUNNING" {
		t.Fatalf("b's invocation was failed before its lease lapsed: %+v", got)
	}
	var reaped invocation
	for wait := time.Now().Add(30 * time.Second); ; {
		reaped = status(onB)
		if reaped.Status != "RUNNING" {
			break
		}
		if time.Now().After(wait) {
			t.Fatal("replica a never reaped the dead replica's invocation")
		}
		time.Sleep(500 * time.Millisecond)
	}
	if since := time.Since(killed); since < 2*time.Second {
		t.Fatalf("reaped %v after the kill, before the 3s lease could lapse", since)
	}
	if reaped.Status != "FAILED" || reaped.Cause == nil || reaped.Cause.Code != "INTERNAL_ERROR" {
		t.Fatalf("reaped invocation = %+v", reaped)
	}
	for wait := time.Now().Add(30 * time.Second); jobs()["invoke-"+onB.ID] != ""; {
		if time.Now().After(wait) {
			t.Fatal("the dead replica's job container was not removed")
		}
		time.Sleep(time.Second)
	}
	// Several reap rounds later, a's own work is untouched.
	time.Sleep(4 * time.Second)
	if got := status(onA); got.Status != "RUNNING" {
		t.Fatalf("a's own invocation = %+v", got)
	}
	if jobs()["invoke-"+onA.ID] != ownerA {
		t.Fatal("replica a's own job container was removed")
	}
	// Sessions are not shared between replicas yet: the dead replica's
	// session is adopted by the next server that starts (docs/functions.md).
}
