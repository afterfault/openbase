// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

// replica starts another control plane on the stack's database and network
// with its own listener and replica ID. It returns the base URL and a stop.
func (f *stack) replica(t *testing.T, id string) (string, func()) {
	t.Helper()
	lc := net.ListenConfig{}
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	base := "http://" + addr
	// Each replica needs its own internal listener on the session network.
	gw := strings.TrimSpace(command(t, "network", "inspect", "--format", "{{range .IPAM.Config}}{{.Gateway}}{{end}}", f.network))
	iln, err := lc.Listen(t.Context(), "tcp", net.JoinHostPort(gw, "0"))
	if err != nil {
		t.Fatal(err)
	}
	internal := iln.Addr().String()
	_ = iln.Close()
	t.Setenv("OPENBASE_INTERNAL_LISTEN_ADDR", internal)
	t.Setenv("OPENBASE_INTERNAL_URL", "http://"+internal)
	t.Setenv("OPENBASE_LISTEN_ADDR", addr)
	t.Setenv("OPENBASE_PUBLIC_URL", base)
	t.Setenv("OPENBASE_REPLICA_ID", id)
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan error, 1)
	go func() { done <- serve(ctx) }()
	deadline := time.Now().Add(40 * time.Second)
	for {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("replica readiness timed out")
		}
		select {
		case err := <-done:
			cancel()
			t.Fatalf("replica stopped: %v", err)
		case <-time.After(80 * time.Millisecond):
		}
		resp, err := http.Get(base + "/readyz") //nolint:noctx // test poll
		if err != nil {
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode == 200 {
			break
		}
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := <-done; err != nil {
			t.Errorf("stop replica: %v", err)
		}
	}
	t.Cleanup(stop)
	return base, stop
}

func (f *stack) sql(t *testing.T, query string, args ...any) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background()) //nolint:errcheck // test connection
	if _, err := conn.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *stack) on(base string) *stack {
	g := *f
	g.base = base
	return &g
}

type extraView struct {
	Status, StartPath, FailureReason string
}

func (f *stack) extraOf(t *testing.T, key, id string) extraView {
	t.Helper()
	var v extraView
	f.json(t.Context(), "GET", "/v1/x/sessions/"+id, key, "").expect(t, 200, &v)
	return v
}

func waitFor(t *testing.T, what string, wait time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (f *stack) readyWarm(t *testing.T) []store.Warm {
	t.Helper()
	rows, err := f.db.Warms(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var ready []store.Warm
	for _, w := range rows {
		if w.State == "ready" {
			ready = append(ready, w)
		}
	}
	return ready
}

func containerNames(t *testing.T, network string) []string {
	t.Helper()
	out := command(t, "ps", "-a", "--filter", "label=openbase.network="+network, "--format", "{{.Names}}")
	return strings.Fields(out)
}

func TestWarmPool(t *testing.T) {
	t.Setenv("OPENBASE_WARM_POOLS", "default:size=2")
	t.Setenv("OPENBASE_REPLICA_LEASE", "2s")
	f := newStack(t)
	waitFor(t, "two ready warm sandboxes", 60*time.Second, func() bool { return len(f.readyWarm(t)) == 2 })
	ready := f.readyWarm(t)

	t.Run("claim is fast, fresh and never reused", func(t *testing.T) {
		began := time.Now()
		b := f.create(t, f.key, "{}")
		took := time.Since(began)
		t.Logf("warm create took %s", took)
		if took > time.Second {
			t.Fatalf("warm create took %s, want under 1s", took)
		}
		if v := f.extraOf(t, f.key, b.ID); v.StartPath != "warm" {
			t.Fatalf("start path %q, want warm", v.StartPath)
		}
		names := containerNames(t, f.network)
		if !strings.Contains(strings.Join(names, " "), "openbase-session-"+b.ID) {
			t.Fatalf("claimed sandbox not renamed for the session: %v", names)
		}
		c := dial(t, b.ConnectURL)
		var targets struct{ TargetInfos []struct{ Type, URL string } }
		cdp(t, c, "Target.getTargets", map[string]any{}, "", &targets)
		for _, ti := range targets.TargetInfos {
			if ti.Type == "page" && ti.URL != "about:blank" {
				t.Fatalf("claimed browser was not fresh: %s", ti.URL)
			}
		}
		_ = c.CloseNow()
		f.release(t, f.key, b.ID)
		waitFor(t, "session sandbox removed", 20*time.Second, func() bool {
			return !strings.Contains(strings.Join(containerNames(t, f.network), " "), "openbase-session-"+b.ID)
		})
		rows, _ := f.db.Warms(t.Context())
		claimed := map[string]bool{}
		for _, w := range ready {
			claimed[w.ID] = true
		}
		used := 0
		for _, w := range rows {
			if claimed[w.ID] {
				used++
			}
		}
		if used != 1 {
			t.Fatalf("%d of the original warm sandboxes remain, want 1 (one was consumed)", used)
		}
		waitFor(t, "pool refilled", 60*time.Second, func() bool { return len(f.readyWarm(t)) == 2 })
	})

	t.Run("incompatible settings bypass the pool", func(t *testing.T) {
		b := f.create(t, f.key, `{"browserSettings":{"viewport":{"width":800,"height":600}}}`)
		if v := f.extraOf(t, f.key, b.ID); v.StartPath != "cold:viewport" {
			t.Fatalf("start path %q, want cold:viewport", v.StartPath)
		}
		if n := len(f.readyWarm(t)); n != 2 {
			t.Fatalf("bypass consumed a warm sandbox: %d ready", n)
		}
		f.release(t, f.key, b.ID)
	})

	t.Run("a claimed browser enforces the session's navigation policy", func(t *testing.T) {
		b := f.create(t, f.key, `{"browserSettings":{"navigationPolicy":{"blockedUrls":["http://*/claimed-blocked"]}}}`)
		defer f.release(t, f.key, b.ID)
		if v := f.extraOf(t, f.key, b.ID); v.StartPath != "warm" {
			t.Fatalf("start path %q, want warm", v.StartPath)
		}
		c := dial(t, b.ConnectURL)
		defer func() { _ = c.CloseNow() }()
		raw, msg := cdpTry(t, c, 1, "Target.createTarget", map[string]any{"url": "about:blank"}, "")
		if msg != "" {
			t.Fatal(msg)
		}
		var target struct{ TargetID string }
		_ = json.Unmarshal(raw, &target)
		raw, msg = cdpTry(t, c, 2, "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, "")
		if msg != "" {
			t.Fatal(msg)
		}
		var attach struct{ SessionID string }
		_ = json.Unmarshal(raw, &attach)
		raw, msg = cdpTry(t, c, 3, "Page.navigate", map[string]any{"url": "http://x.invalid/claimed-blocked"}, attach.SessionID)
		var res struct{ ErrorText string }
		_ = json.Unmarshal(raw, &res)
		if msg != "" || !strings.Contains(res.ErrorText, "ERR_BLOCKED_BY_CLIENT") {
			t.Fatalf("blocked URL: error %q (%s), want ERR_BLOCKED_BY_CLIENT", res.ErrorText, msg)
		}
		deadline := time.Now().Add(20 * time.Second)
		for {
			var list struct {
				Violations []contract.NavigationViolation
			}
			f.json(t.Context(), "GET", "/v1/x/sessions/"+b.ID+"/navigation-violations", f.key, "").expect(t, 200, &list)
			if len(list.Violations) > 0 {
				break
			}
			if time.Now().After(deadline) {
				out, _ := exec.Command("docker", "logs", "--tail", "40", "openbase-session-"+b.ID).CombinedOutput()
				t.Fatalf("no violation reported for the claimed session; agent log:\n%s", out)
			}
			time.Sleep(500 * time.Millisecond)
		}
	})

	t.Run("sandboxes from older settings are retired, not claimed", func(t *testing.T) {
		stale := f.readyWarm(t)
		conn, err := pgx.Connect(t.Context(), f.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(context.Background()) }()
		if _, err := conn.Exec(t.Context(), "UPDATE warm_sandboxes SET spec='stale'"); err != nil {
			t.Fatal(err)
		}
		b := f.create(t, f.key, "{}")
		if v := f.extraOf(t, f.key, b.ID); v.StartPath != "cold:pool_empty" {
			t.Fatalf("start path %q, want cold:pool_empty", v.StartPath)
		}
		f.release(t, f.key, b.ID)
		waitFor(t, "stale sandboxes removed and the pool refilled", 60*time.Second, func() bool {
			names := strings.Join(containerNames(t, f.network), " ")
			for _, w := range stale {
				if strings.Contains(names, "openbase-warm-"+w.ID) {
					return false
				}
			}
			return len(f.readyWarm(t)) == 2
		})
	})

	t.Run("a failed claim falls back to a cold start", func(t *testing.T) {
		warm := f.readyWarm(t)
		for _, w := range warm {
			command(t, "pause", w.RuntimeID)
		}
		t.Cleanup(func() {
			for _, w := range warm {
				_ = exec.Command("docker", "unpause", w.RuntimeID).Run() //nolint:noctx // best-effort cleanup
			}
		})
		b := f.create(t, f.key, "{}")
		v := f.extraOf(t, f.key, b.ID)
		if v.StartPath != "cold:claim_failed" {
			t.Fatalf("start path %q, want cold:claim_failed", v.StartPath)
		}
		f.release(t, f.key, b.ID)
	})
}

func TestReplicas(t *testing.T) {
	t.Setenv("OPENBASE_REPLICA_LEASE", "2s")
	t.Setenv("OPENBASE_REPLICA_ID", "replica-a")
	f := newStack(t)
	bBase, stopB := f.replica(t, "replica-b")
	b := f.on(bBase)

	t.Run("release through a replica that does not own the session", func(t *testing.T) {
		s := f.create(t, f.key, "{}")
		b.release(t, f.key, s.ID)
	})

	t.Run("concurrency is enforced across replicas", func(t *testing.T) {
		s1 := f.create(t, f.key, "{}")
		s2 := b.create(t, f.key, "{}")
		f.json(t.Context(), "POST", "/v1/sessions", f.key, "{}").expect(t, 429, nil)
		b.json(t.Context(), "POST", "/v1/sessions", f.key, "{}").expect(t, 429, nil)
		f.release(t, f.key, s1.ID)
		b.release(t, f.key, s2.ID)
	})

	t.Run("clients on another replica keep a session alive", func(t *testing.T) {
		s := f.create(t, f.key, "{}")
		connect := strings.Replace(s.ConnectURL, strings.TrimPrefix(f.base, "http://"), strings.TrimPrefix(bBase, "http://"), 1)
		c := dial(t, connect)
		stop := keepReading(c)
		time.Sleep(4 * time.Second) // well past the 800ms disconnect grace
		if v := f.extraOf(t, f.key, s.ID); v.Status != store.Running {
			t.Fatalf("session with a remote client ended: %s", v.Status)
		}
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		_ = c.Close(1000, "")
		f.waitStatus(t, s, store.Completed, "", 15*time.Second)
	})

	// leader_leases.name is the primary key, so this only shows the lease is
	// held; TestLeaderStepsDownWhenRenewalsStall checks a single leader.
	t.Run("leader lease held", func(t *testing.T) {
		var holders int
		conn, err := pgx.Connect(t.Context(), f.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background()) //nolint:errcheck // test connection
		if err := conn.QueryRow(t.Context(), "SELECT count(*) FROM leader_leases WHERE name='leader' AND expires_at > now()").Scan(&holders); err != nil || holders != 1 {
			t.Fatalf("%d leaders (%v)", holders, err)
		}
	})

	t.Run("sessions survive a replica crash", func(t *testing.T) {
		s := f.create(t, f.key, `{"keepAlive":true}`)
		// Stop replica b, then make the database look as if replica a had
		// crashed while owning the session: owner set, heartbeat going stale.
		stopB()
		f.stop()
		f.sql(t, "UPDATE sessions SET owner='replica-a' WHERE id=$1", s.ID)
		f.sql(t, "INSERT INTO control_replicas(id,nonce,heartbeat_at) VALUES('replica-a','crashed',now())")
		began := time.Now()
		cBase, _ := f.replica(t, "replica-c")
		c := f.on(cBase)
		var owner string
		waitFor(t, "adoption by replica-c", 30*time.Second, func() bool {
			conn, err := pgx.Connect(t.Context(), f.dsn)
			if err != nil {
				return false
			}
			defer conn.Close(context.Background()) //nolint:errcheck // test connection
			_ = conn.QueryRow(t.Context(), "SELECT coalesce(owner,'') FROM sessions WHERE id=$1", s.ID).Scan(&owner)
			return owner == "replica-c"
		})
		t.Logf("adopted after %s", time.Since(began))
		if v := c.extraOf(t, f.key, s.ID); v.Status != store.Running {
			t.Fatalf("session did not survive: %s %s", v.Status, v.FailureReason)
		}
		connect := strings.Replace(s.ConnectURL, strings.TrimPrefix(f.base, "http://"), strings.TrimPrefix(cBase, "http://"), 1)
		cc := dial(t, connect)
		var version struct{ Product string }
		cdp(t, cc, "Browser.getVersion", map[string]any{}, "", &version)
		if version.Product == "" {
			t.Fatal("no browser behind the adopted session")
		}
		_ = cc.CloseNow()
		c.release(t, f.key, s.ID)
	})
}
