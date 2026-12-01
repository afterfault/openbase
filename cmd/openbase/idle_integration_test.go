// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/store"
	"github.com/google/uuid"
)

// testIdleSleep: a session with idleTimeoutSec freezes after that long
// without CDP traffic, thaws on a client message or a new connection, and
// the ledger meters only the time it ran. It also checks the sandbox's
// heartbeat endpoint and that the watchdog reaps an orphaned process.
func testIdleSleep(t *testing.T, f *stack) {
	b := f.create(t, f.key, `{"keepAlive":true,"idleTimeoutSec":10}`)
	container := "openbase-session-" + b.ID
	paused := func() bool { return command(t, "inspect", "-f", "{{.State.Paused}}", container) == "true" }
	waitPaused := func(want bool, within time.Duration) {
		t.Helper()
		deadline := time.Now().Add(within)
		for paused() != want {
			if time.Now().After(deadline) {
				t.Fatalf("paused=%v not reached in %s", want, within)
			}
			time.Sleep(250 * time.Millisecond)
		}
	}

	// The watchdog reaps a process that lost its parent inside the sandbox.
	pid := strings.TrimSpace(command(t, "exec", container, "sh", "-c", "sleep 300 >/dev/null 2>&1 & echo $!"))
	deadline := time.Now().Add(9 * time.Second)
	for command(t, "exec", container, "sh", "-c", "if kill -0 "+pid+" 2>/dev/null; then echo alive; else echo gone; fi") != "gone" {
		if time.Now().After(deadline) {
			t.Fatal("orphaned process was not reaped")
		}
		time.Sleep(500 * time.Millisecond)
	}

	// ...but not the browser's crash handler, which init adopts by design.
	if command(t, "exec", container, "sh", "-c", "grep -l '^chrome_crashpad' /proc/[0-9]*/comm 2>/dev/null | wc -l") == "0" {
		t.Fatal("the watchdog killed the browser's crash handler")
	}
	conn := dial(t, b.ConnectURL)
	cdp(t, conn, "Browser.getVersion", map[string]any{}, "", nil)
	// The heartbeat endpoint answers the session's own agent only.
	host := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", f.network)
	alive := func(token, id string) int {
		req, err := http.NewRequestWithContext(t.Context(), "GET", "http://"+net.JoinHostPort(host, "8081")+"/internal/v1/sessions/"+id+"/alive", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	signer := auth.NewSigner(f.secret)
	if code := alive(signer.AgentToken(b.ID), b.ID); code != 200 {
		t.Fatalf("alive: %d", code)
	}
	if code := alive(signer.AgentToken(uuid.NewString()), b.ID); code != 401 {
		t.Fatalf("cross-session heartbeat: %d", code)
	}
	if code := alive("", b.ID); code != 401 {
		t.Fatalf("anonymous heartbeat: %d", code)
	}
	ghost := uuid.NewString()
	if code := alive(signer.AgentToken(ghost), ghost); code != 410 {
		t.Fatalf("unknown session heartbeat: %d", code)
	}

	// An idle open connection: the sandbox freezes, and the next message
	// thaws it and is answered.
	waitPaused(true, 20*time.Second)
	// The sandbox freezes before the store records it: allow a round trip.
	for wait := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		r, err := f.db.Lookup(t.Context(), b.ID)
		if err == nil && r.PausedAt != nil && r.Status == store.Running {
			break
		}
		if time.Now().After(wait) {
			t.Fatalf("store does not show the pause: %+v %v", r.PausedAt, err)
		}
	}
	cdp(t, conn, "Browser.getVersion", map[string]any{}, "", nil)
	if paused() {
		t.Fatal("answered while paused")
	}
	_ = conn.CloseNow()
	// A live view reading the pages wakes it, rather than failing on the
	// frozen sandbox.
	waitPaused(true, 20*time.Second)
	f.json(t.Context(), "GET", "/live/"+b.ID+"/pages?signingKey="+url.QueryEscape(b.SigningKey), "", "").expect(t, 200, nil)
	if paused() {
		t.Fatal("live pages answered while paused")
	}
	// No connection at all: a new one thaws it.
	waitPaused(true, 20*time.Second)
	conn = dial(t, b.ConnectURL)
	cdp(t, conn, "Browser.getVersion", map[string]any{}, "", nil)
	// Events from the browser alone are not activity: a page logging every
	// 200 ms, its events streaming to this open connection, still sleeps.
	page := attachPage(t, conn, "")
	cdp(t, conn, "Runtime.enable", map[string]any{}, page, nil)
	evalString(t, conn, page, `setInterval(() => console.log("tick"), 200); "ok"`)
	waitPaused(true, 25*time.Second)
	cdp(t, conn, "Browser.getVersion", map[string]any{}, "", nil)
	_ = conn.CloseNow()
	f.release(t, f.key, b.ID)
	// Just ended: still answered, so the agent keeps running while the
	// owner saves state and removes the sandbox (410 comes after endGrace).
	if code := alive(signer.AgentToken(b.ID), b.ID); code != 200 {
		t.Fatalf("just-ended session heartbeat: %d", code)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	events, err := f.db.UsageEvents(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	var active int64
	var pausedAt time.Time
	for _, e := range events {
		count[e.Kind]++
		switch e.Kind {
		case store.UsageActive:
			active += e.Quantity
			if !pausedAt.IsZero() && e.PeriodStart.Before(pausedAt) {
				t.Fatalf("heartbeat %v..%v starts inside a pause", e.PeriodStart, e.PeriodEnd)
			}
		case store.UsagePaused:
			pausedAt = e.At
		case store.UsageResumed:
			pausedAt = time.Time{}
		}
	}
	if count[store.UsageClaimed] != 1 || count[store.UsageStopped] != 1 || count[store.UsagePaused] != 4 || count[store.UsageResumed] != 4 || active < 20 {
		t.Fatalf("ledger %v, %d active seconds", count, active)
	}
}

// testIdleSave: a persisting session that slept past the heartbeat interval
// and then ends keeps its context. The thaw makes the agent's watchdog
// heartbeat at once, while the owner exports the profile; that heartbeat
// must not stop the browser.
func testIdleSave(t *testing.T, f *stack) {
	var made struct{ ID string }
	f.json(t.Context(), "POST", "/v1/contexts", f.key, `{}`).expect(t, 201, &made)
	b := f.create(t, f.key, `{"keepAlive":true,"idleTimeoutSec":10,"browserSettings":{"context":{"id":"`+made.ID+`","persist":true}}}`)
	container := "openbase-session-" + b.ID
	conn := dial(t, b.ConnectURL)
	expires := float64(time.Now().Add(24 * time.Hour).Unix())
	cdp(t, conn, "Storage.setCookies", map[string]any{"cookies": []map[string]any{{"name": "kept", "value": "after-sleep", "domain": "save.test", "path": "/", "expires": expires}}}, "", nil)
	_ = conn.CloseNow()
	deadline := time.Now().Add(25 * time.Second)
	for command(t, "inspect", "-f", "{{.State.Paused}}", container) != "true" {
		if time.Now().After(deadline) {
			t.Fatal("session did not sleep")
		}
		time.Sleep(250 * time.Millisecond)
	}
	// Asleep longer than the agent's 30 s heartbeat interval.
	time.Sleep(35 * time.Second)
	f.release(t, f.key, b.ID)
	deadline = time.Now().Add(time.Minute)
	for {
		var row *contextRow
		rows := f.contexts(t, f.key, "")
		for i := range rows {
			if rows[i].ID == made.ID {
				row = &rows[i]
			}
		}
		if row != nil && row.Saved && !row.InUse {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("context not saved and unlocked after the session ended: %+v", row)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if got := browserCookies(t, f, made.ID); got["save.test/kept"] != "after-sleep" {
		t.Fatalf("cookie lost when the session ended asleep: %v", got)
	}
}
