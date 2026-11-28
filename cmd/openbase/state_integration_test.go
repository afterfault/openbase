// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestStateStore covers core Sprint 3 with real Chromium: cookies a
// persisting session wrote survive a SIGKILL of its sandbox, with and without
// the control plane down (a node losing power), and a running session forks
// into parallel sessions that start with its cookies.
func TestStateStore(t *testing.T) {
	t.Setenv("OPENBASE_TEST_DEFAULT_CONCURRENCY", "24")
	t.Setenv("OPENBASE_WARM_POOL_SIZE", envOr("OPENBASE_TEST_FORK_POOL", "10"))
	f := newStackOn(t, envOr("OPENBASE_SESSION_NETWORK", "openbase-state-"+uuid.NewString()))
	t.Run("SIGKILL keeps every cookie written before it", func(t *testing.T) {
		testKillKeepsCookies(t, f, false)
	})
	t.Run("node loss keeps every cookie written before it", func(t *testing.T) {
		testKillKeepsCookies(t, f, true)
	})
	t.Run("a clean end keeps session cookies", func(t *testing.T) {
		testCleanEndKeepsSessionCookies(t, f)
	})
	t.Run("fork 10 starts logged in", func(t *testing.T) {
		testFork(t, f, 10)
	})
}

// testKillKeepsCookies writes a cookie a second for ten seconds into a
// persisting session, kills its sandbox with SIGKILL 3 s after the last one
// (with the control plane stopped too when node is set) and checks that the
// next session with the context has all of them.
func testKillKeepsCookies(t *testing.T, f *stack, node bool) {
	var made struct{ ID string }
	f.json(t.Context(), "POST", "/v1/contexts", f.key, "{}").expect(t, 201, &made)
	b := f.create(t, f.key, `{"keepAlive":true,"browserSettings":{"context":{"id":"`+made.ID+`","persist":true}}}`)
	conn := dial(t, b.ConnectURL)
	expires := float64(time.Now().Add(24 * time.Hour).Unix())
	const n = 10
	for i := range n {
		cdp(t, conn, "Storage.setCookies", map[string]any{"cookies": []map[string]any{{
			"name": "c" + strconv.Itoa(i), "value": "v" + strconv.Itoa(i), "domain": "kill.test", "path": "/", "expires": expires,
		}}}, "", nil)
		time.Sleep(time.Second)
	}
	_ = conn.CloseNow()
	time.Sleep(2 * time.Second) // 3 s after the last write, with the sleep above
	if node {
		f.stop()
	}
	command(t, "kill", "-s", "KILL", "openbase-session-"+b.ID)
	if node {
		f.start(t)
	}
	waitUnlocked(t, f, made.ID)
	got := browserCookies(t, f, made.ID)
	var lost []string
	for i := range n {
		if got["kill.test/c"+strconv.Itoa(i)] != "v"+strconv.Itoa(i) {
			lost = append(lost, "c"+strconv.Itoa(i))
		}
	}
	if len(lost) > 0 {
		t.Fatalf("%d of %d cookies lost after SIGKILL: %v (have %v)", len(lost), n, lost, got)
	}
}

// waitUnlocked waits until no session holds context id for writing.
func waitUnlocked(t *testing.T, f *stack, id string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		var row *contextRow
		rows := f.contexts(t, f.key, "")
		for i := range rows {
			if rows[i].ID == id {
				row = &rows[i]
			}
		}
		if row != nil && !row.InUse {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("context still locked: %+v", row)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// testCleanEndKeepsSessionCookies: a session cookie (no expiry, which
// Chromium never writes to its database) survives a clean end, as a
// persistent one does.
func testCleanEndKeepsSessionCookies(t *testing.T, f *stack) {
	var made struct{ ID string }
	f.json(t.Context(), "POST", "/v1/contexts", f.key, "{}").expect(t, 201, &made)
	b := f.create(t, f.key, `{"keepAlive":true,"browserSettings":{"context":{"id":"`+made.ID+`","persist":true}}}`)
	conn := dial(t, b.ConnectURL)
	cdp(t, conn, "Storage.setCookies", map[string]any{"cookies": []map[string]any{
		{"name": "sess", "value": "s1", "domain": "clean.test", "path": "/"},
		{"name": "keep", "value": "k1", "domain": "clean.test", "path": "/", "expires": float64(time.Now().Add(24 * time.Hour).Unix())},
	}}, "", nil)
	_ = conn.CloseNow()
	time.Sleep(2 * time.Second)
	f.release(t, f.key, b.ID)
	waitUnlocked(t, f, made.ID)
	got := browserCookies(t, f, made.ID)
	if got["clean.test/sess"] != "s1" || got["clean.test/keep"] != "k1" {
		t.Fatalf("cookies after a clean end: %v", got)
	}
}

// testFork forks a running session n ways and checks every fork has the
// source's cookie and the source keeps running.
func testFork(t *testing.T, f *stack, n int) {
	src := f.create(t, f.key, `{"keepAlive":true}`)
	defer f.release(t, f.key, src.ID)
	conn := dial(t, src.ConnectURL)
	expires := float64(time.Now().Add(24 * time.Hour).Unix())
	cdp(t, conn, "Storage.setCookies", map[string]any{"cookies": []map[string]any{{
		"name": "sid", "value": "signed-in", "domain": "fork.test", "path": "/", "expires": expires, "httpOnly": true, "secure": true,
	}}}, "", nil)
	// Let the pool refill after the source's claim.
	time.Sleep(20 * time.Second)
	var out struct {
		SourceID string
		Sessions []browser
		Failed   int
		Error    string
	}
	start := time.Now()
	f.json(t.Context(), "POST", "/v1/sessions/"+src.ID+"/fork", f.key, fmt.Sprintf(`{"count":%d}`, n)).expect(t, 201, &out)
	took := time.Since(start)
	t.Logf("fork(%d) answered in %s", n, took.Round(time.Millisecond))
	if out.SourceID != src.ID || len(out.Sessions) != n || out.Failed != 0 {
		t.Fatalf("fork: %+v", out)
	}
	for _, b := range out.Sessions {
		c := dial(t, b.ConnectURL)
		var got struct {
			Cookies []struct{ Name, Value, Domain string }
		}
		cdp(t, c, "Storage.getCookies", map[string]any{}, "", &got)
		_ = c.CloseNow()
		ok := false
		for _, k := range got.Cookies {
			ok = ok || (strings.TrimPrefix(k.Domain, ".") == "fork.test" && k.Name == "sid" && k.Value == "signed-in")
		}
		if !ok {
			t.Errorf("fork %s does not have the source's cookie: %+v", b.ID, got.Cookies)
		}
		f.release(t, f.key, b.ID)
	}
	cdp(t, conn, "Browser.getVersion", map[string]any{}, "", nil)
	_ = conn.CloseNow()
	// A sleeping or ended source cannot be forked.
	f.json(t.Context(), "POST", "/v1/sessions/"+uuid.NewString()+"/fork", f.key, "{}").expect(t, 404, nil)
	f.json(t.Context(), "POST", "/v1/sessions/"+src.ID+"/fork", f.key, `{"count":0}`).expect(t, 400, nil)
}
