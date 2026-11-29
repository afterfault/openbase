// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

// processReplica runs another control plane on a's database and session
// network as a separate process, so a test can SIGKILL it. Its agents call
// back to a's internal listener, as they would through the shared internal
// Service of a multi-replica install. It returns the replica's stack view and
// a kill that waits for the process to exit.
// env is added to the replica's environment, after the test's own.
func processReplica(t *testing.T, a *stack, id string, env ...string) (*stack, func()) {
	t.Helper()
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
	gw := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", a.network)
	if ln, err = lc.Listen(t.Context(), "tcp", net.JoinHostPort(gw, "0")); err != nil {
		t.Fatal(err)
	}
	internal := ln.Addr().String()
	_ = ln.Close()
	logs := &syncWriter{w: &bytes.Buffer{}}
	proc := exec.Command(bin, "serve") // #nosec G204 -- the binary this test just built.
	proc.Env = append(os.Environ(), "OPENBASE_REPLICA_ID="+id, "OPENBASE_LISTEN_ADDR="+addr, "OPENBASE_PUBLIC_URL=http://"+addr,
		"OPENBASE_INTERNAL_LISTEN_ADDR="+internal, "OPENBASE_INTERNAL_URL=http://"+net.JoinHostPort(gw, "8081"))
	proc.Env = append(proc.Env, env...)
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
			t.Logf("replica %s output:\n%s", id, logs.String())
		}
	})
	b := a.on("http://" + addr)
	deadline := time.Now().Add(40 * time.Second)
	for {
		resp, err := http.Get(b.base + "/readyz") //nolint:noctx // test poll
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		select {
		case <-exited:
			t.Fatalf("replica %s exited: %v\n%s", id, waitErr, logs.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("replica %s is not ready:\n%s", id, logs.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
	kill := func() {
		t.Helper()
		if err := proc.Process.Signal(syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		<-exited
	}
	return b, kill
}

// TestReplicaKilledMidSession kills the replica that owns a session, and
// holds its only client, with SIGKILL. The client sees its connection drop
// once and reconnects through the surviving replica: the browser and its page
// are still there, the survivor adopts the session after the lease, and the
// session never ends as session_lost. It ends normally when the client leaves.
func TestReplicaKilledMidSession(t *testing.T) {
	// Long enough that the reconnect below lands well inside it.
	const lease = 5 * time.Second
	t.Setenv("OPENBASE_REPLICA_LEASE", lease.String())
	t.Setenv("OPENBASE_REPLICA_ID", "replica-a")
	a := newStackOn(t, "openbase-kill-"+uuid.NewString()[:8])
	b, kill := processReplica(t, a, "replica-b")
	owner := func(id string) string {
		t.Helper()
		conn, err := pgx.Connect(t.Context(), a.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background()) //nolint:errcheck // test connection
		var o string
		if err := conn.QueryRow(t.Context(), "SELECT coalesce(owner,'') FROM sessions WHERE id=$1", id).Scan(&o); err != nil {
			t.Fatal(err)
		}
		return o
	}

	// A session without keepAlive, created through b: b owns it, and its
	// only client is connected through b.
	s := b.create(t, a.key, "{}")
	if o := owner(s.ID); o != "replica-b" {
		t.Fatalf("owner %q, want replica-b", o)
	}
	if !strings.Contains(s.ConnectURL, strings.TrimPrefix(b.base, "http://")) {
		t.Fatal("connect URL does not point at replica b")
	}
	c := dial(t, s.ConnectURL)
	page := attachPage(t, c, "data:text/html,<title>kept</title>")
	cdp(t, c, "Runtime.evaluate", map[string]any{"expression": "window.marker = 'before the crash'"}, page, nil)
	// A second one whose client comes back only after the adoption.
	late := b.create(t, a.key, "{}")
	lc := dial(t, late.ConnectURL)
	cdp(t, lc, "Runtime.evaluate", map[string]any{"expression": "window.marker = 'late'"}, attachPage(t, lc, "data:text/html,<title>kept</title>"), nil)

	kill()
	killed := time.Now()
	// sinceBeat is how long ago b's last heartbeat was, by the database's
	// clock: the lease runs from there, not from the kill.
	sinceBeat := func() time.Duration {
		t.Helper()
		conn, err := pgx.Connect(t.Context(), a.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background()) //nolint:errcheck // test connection
		var ms float64
		if err := conn.QueryRow(t.Context(), "SELECT extract(epoch FROM clock_timestamp()-heartbeat_at)*1000 FROM control_replicas WHERE id='replica-b'").Scan(&ms); err != nil {
			t.Fatal(err)
		}
		return time.Duration(ms) * time.Millisecond
	}
	// The client's connection drops: one disconnect, no CDP error frames.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	err := wsjson.Write(ctx, c, map[string]any{"id": 99, "method": "Browser.getVersion", "params": map[string]any{}})
	for err == nil {
		var msg struct{ ID int }
		if err = wsjson.Read(ctx, c, &msg); err == nil && msg.ID == 99 {
			t.Fatal("replica b still answered after SIGKILL")
		}
	}
	dropped := ctx.Err() == nil
	cancel()
	if !dropped {
		t.Fatal("the client's connection did not drop when its replica died")
	}
	_ = c.CloseNow()
	_ = lc.CloseNow()

	// One reconnect, through a, at once: before the lease lapses.
	connect := strings.Replace(s.ConnectURL, strings.TrimPrefix(b.base, "http://"), strings.TrimPrefix(a.base, "http://"), 1)
	c2 := dial(t, connect)
	if since := sinceBeat(); since >= lease || owner(s.ID) != "replica-b" {
		t.Fatalf("reconnected %s after b's last heartbeat (owner %q), not before the %s lease lapsed", since, owner(s.ID), lease)
	}
	var targets struct {
		TargetInfos []struct{ TargetID, Type, Title string }
	}
	cdp(t, c2, "Target.getTargets", map[string]any{}, "", &targets)
	var target string
	for _, ti := range targets.TargetInfos {
		if ti.Type == "page" && ti.Title == "kept" {
			target = ti.TargetID
		}
	}
	if target == "" {
		t.Fatalf("the page did not survive the replica: %+v", targets.TargetInfos)
	}
	var attached struct{ SessionID string }
	cdp(t, c2, "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true}, "", &attached)
	if got := evalString(t, c2, attached.SessionID, "window.marker"); got != "before the crash" {
		t.Fatalf("page state after reconnect: %q", got)
	}

	waitFor(t, "adoption by replica-a", 30*time.Second, func() bool { return owner(s.ID) == "replica-a" })
	since := sinceBeat()
	t.Logf("adopted %s after the kill, %s after b's last heartbeat", time.Since(killed).Round(100*time.Millisecond), since.Round(100*time.Millisecond))
	if since < lease {
		t.Fatalf("adopted %s after b's last heartbeat, before the %s lease lapsed", since, lease)
	}
	// The late client reconnects after the adoption, within the reattach
	// window an adopted session without clients gets.
	if o := owner(late.ID); o != "replica-a" {
		t.Fatalf("late session owner %q", o)
	}
	lc2 := dial(t, strings.Replace(late.ConnectURL, strings.TrimPrefix(b.base, "http://"), strings.TrimPrefix(a.base, "http://"), 1))
	cdp(t, lc2, "Target.getTargets", map[string]any{}, "", &targets)
	var latePage string
	for _, ti := range targets.TargetInfos {
		if ti.Type == "page" && ti.Title == "kept" {
			latePage = ti.TargetID
		}
	}
	var lateAttached struct{ SessionID string }
	cdp(t, lc2, "Target.attachToTarget", map[string]any{"targetId": latePage, "flatten": true}, "", &lateAttached)
	if got := evalString(t, lc2, lateAttached.SessionID, "window.marker"); got != "late" {
		t.Fatalf("late page state: %q", got)
	}
	// Both stay up past that window while their clients are connected.
	stop, stopLate := keepReading(c2), keepReading(lc2)
	time.Sleep(session.ReattachWindow + 3*time.Second)
	if err := stop(); err != nil {
		t.Fatalf("the reconnected client lost its connection: %v", err)
	}
	if err := stopLate(); err != nil {
		t.Fatalf("the late client lost its connection: %v", err)
	}
	for _, id := range []string{s.ID, late.ID} {
		if v := a.extraOf(t, a.key, id); v.Status != store.Running {
			t.Fatalf("adopted session: %s %s", v.Status, v.FailureReason)
		}
	}
	if got := evalString(t, c2, attached.SessionID, "window.marker"); got != "before the crash" {
		t.Fatalf("page state after adoption: %q", got)
	}
	// The client leaves: the session ends normally, not as session_lost.
	_ = c2.Close(websocket.StatusNormalClosure, "")
	_ = lc2.Close(websocket.StatusNormalClosure, "")
	a.waitStatus(t, s, store.Completed, "", 20*time.Second)
	a.waitStatus(t, late, store.Completed, "", 20*time.Second)
}
