// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

func dial(t *testing.T, connect string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, connect, nil) //nolint:bodyclose // Dial owns the HTTP upgrade response body.
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("gateway upgrade failed (HTTP %d)", status)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	return c
}
func cdp(t *testing.T, c *websocket.Conn, method string, params any, session string, dst any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := map[string]any{"id": 1, "method": method, "params": params}
	if session != "" {
		cmd["sessionId"] = session
	}
	if err := wsjson.Write(ctx, c, cmd); err != nil {
		t.Fatalf("write %s: %v", method, err)
	}
	for {
		var result struct {
			ID     int
			Result json.RawMessage
			Error  *struct{ Code int }
		}
		if err := wsjson.Read(ctx, c, &result); err != nil {
			t.Fatalf("read %s: %v", method, err)
		}
		if result.ID != 1 {
			continue
		}
		if result.Error != nil {
			t.Fatalf("%s returned CDP error %d", method, result.Error.Code)
		}
		if dst != nil {
			if err := json.Unmarshal(result.Result, dst); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
}
func testDisconnect(t *testing.T, f *stack) {
	b := f.create(t, f.key, "{}")
	first := dial(t, b.ConnectURL)
	second := dial(t, b.ConnectURL)
	cdp(t, first, "Browser.getVersion", map[string]any{}, "", nil)
	_ = first.Close(websocket.StatusNormalClosure, "")
	time.Sleep(time.Second)
	cdp(t, second, "Browser.getVersion", map[string]any{}, "", nil)
	_ = second.Close(websocket.StatusNormalClosure, "")
	reconnected := dial(t, b.ConnectURL)
	time.Sleep(time.Second)
	cdp(t, reconnected, "Browser.getVersion", map[string]any{}, "", nil)
	var logs []struct {
		Method            string
		Request, Response *struct{ Timestamp int64 }
	}
	f.json(t.Context(), "GET", "/v1/sessions/"+b.ID+"/logs", f.key, "").expect(t, 200, &logs)
	observed := false
	for _, e := range logs {
		if e.Method == "Browser.getVersion" && e.Request != nil && e.Response != nil {
			observed = true
		}
	}
	if !observed {
		t.Fatal("completed CDP command absent from persisted logs")
	}
	_ = reconnected.Close(websocket.StatusNormalClosure, "")
	f.waitStatus(t, b, store.Completed, "", 6*time.Second)
}
func testFailures(t *testing.T, f *stack) {
	t.Run("unexpected container exit", func(t *testing.T) {
		b := f.create(t, f.key, `{"keepAlive":true}`)
		command(t, "kill", "openbase-session-"+b.ID)
		f.waitStatus(t, b, store.Failed, contract.FailureRuntime, 8*time.Second)
	})
	t.Run("Chromium crash", func(t *testing.T) {
		b := f.create(t, f.key, `{"keepAlive":true}`)
		c := dial(t, b.ConnectURL)
		if err := wsjson.Write(t.Context(), c, map[string]any{"id": 1, "method": "Browser.crash"}); err != nil {
			t.Fatal(err)
		}
		f.waitStatus(t, b, store.Failed, contract.FailureBrowserCrashed, 10*time.Second)
	})
	t.Run("renderer exceeds container memory limit", func(t *testing.T) {
		b := f.create(t, f.key, `{"keepAlive":true}`)
		c := dial(t, b.ConnectURL)
		var target struct{ TargetID string }
		cdp(t, c, "Target.createTarget", map[string]any{"url": "about:blank"}, "", &target)
		var attach struct{ SessionID string }
		cdp(t, c, "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, "", &attach)
		// Touch at most 512 MiB in one disposable 384 MiB sandbox. Each page
		// is committed to the cgroup; the host sees a bounded allocation.
		expression := `globalThis.chunks = []; const timer = setInterval(() => {
			const block = new Uint8Array(8 * 1024 * 1024); block.fill(1); globalThis.chunks.push(block);
			if (globalThis.chunks.length === 64) clearInterval(timer);
		}, 60); "started"`
		cdp(t, c, "Runtime.evaluate", map[string]any{"expression": expression}, attach.SessionID, nil)
		// The kernel kills the renderer; Chromium and the session live on.
		deadline := time.Now().Add(20 * time.Second)
		for {
			out := command(t, "exec", "openbase-session-"+b.ID, "cat", "/sys/fs/cgroup/memory.events")
			if m := oomKills.FindStringSubmatch(out); m != nil && m[1] != "0" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the renderer never ran the sandbox out of memory")
			}
			time.Sleep(250 * time.Millisecond)
		}
		time.Sleep(3 * time.Second)
		var now browser
		f.json(t.Context(), "GET", "/v1/sessions/"+b.ID, f.key, "").expect(t, 200, &now)
		if now.Status != store.Running {
			t.Fatalf("after its renderer ran out of memory the session is %s, want RUNNING", now.Status)
		}
		f.release(t, f.key, b.ID)
	})
}

// keepReading keeps c answering the gateway's pings while the test waits on
// something else, as a real CDP client (Playwright, Puppeteer) would.
// coder/websocket only answers pings during a Read, and canceling a Read
// closes the connection, so the loop finishes each round trip and checks for
// stop between them. The returned function stops it and reports any error.
func keepReading(c *websocket.Conn) func() error {
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		for id := 1000; ; id++ {
			select {
			case <-stop:
				done <- nil
				return
			case <-time.After(5 * time.Second):
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := wsjson.Write(ctx, c, map[string]any{"id": id, "method": "Browser.getVersion", "params": map[string]any{}})
			for err == nil {
				var msg struct{ ID int }
				if err = wsjson.Read(ctx, c, &msg); err == nil && msg.ID == id {
					break
				}
			}
			cancel()
			if err != nil {
				done <- err
				return
			}
		}
	}()
	return func() error {
		close(stop)
		return <-done
	}
}
