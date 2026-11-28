// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// slowChromium answers each command after params.delay ms and streams an
// event every 50 ms meanwhile.
func slowChromium(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow() //nolint:errcheck // test
		ctx := r.Context()
		go func() {
			for ctx.Err() == nil {
				_ = c.Write(ctx, websocket.MessageText, []byte(`{"method":"Runtime.consoleAPICalled","params":{"type":"log"}}`))
				time.Sleep(50 * time.Millisecond)
			}
		}()
		for {
			_, msg, err := c.Read(ctx)
			if err != nil {
				return
			}
			var cmd struct {
				ID     int64
				Params struct{ Delay int }
			}
			_ = json.Unmarshal(msg, &cmd)
			go func() {
				time.Sleep(time.Duration(cmd.Params.Delay) * time.Millisecond)
				b, _ := json.Marshal(map[string]any{"id": cmd.ID, "result": map[string]any{}})
				_ = c.Write(ctx, websocket.MessageText, b)
			}()
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

// A client awaiting a slow reply is not idle, however long it waits and
// however many events Chromium sends meanwhile; once answered, idle time
// counts from the client's last command, and events do not reset it.
func TestIdleCountsOutstandingCommands(t *testing.T) {
	chromium := slowChromium(t)
	s := &api{}
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.proxy(w, r, chromium, nil) }))
	defer agent.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(agent.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	defer c.CloseNow() //nolint:errcheck // test
	replies := make(chan int64, 4)
	go func() {
		for {
			_, msg, err := c.Read(ctx)
			if err != nil {
				return
			}
			var m struct{ ID int64 }
			if json.Unmarshal(msg, &m) == nil && m.ID != 0 {
				replies <- m.ID
			}
		}
	}()
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"id":7,"method":"Runtime.evaluate","params":{"delay":1500}}`)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(900 * time.Millisecond)
	if idle := s.idleMS(); idle != 0 {
		t.Fatalf("awaiting a reply, idle %d ms", idle)
	}
	select {
	case id := <-replies:
		if id != 7 {
			t.Fatalf("reply %d", id)
		}
	case <-ctx.Done():
		t.Fatal("no reply")
	}
	time.Sleep(600 * time.Millisecond)
	if idle := s.idleMS(); idle < 1500 {
		t.Fatalf("after the reply, with events streaming: idle %d ms, want the time since the command (>= 1.5 s)", idle)
	}
	// A command Chromium never answers holds the sandbox awake for at most
	// holdLimit.
	f := &inflight{ids: map[int64]time.Time{1: time.Now().Add(-holdLimit - time.Second)}}
	if f.busy(time.Now()) || len(f.ids) != 0 {
		t.Fatal("a command older than holdLimit still counts")
	}
	f.sent([]byte(`{"method":"x","id":3}`))
	f.answered([]byte(`{"id":4,"result":{}}`))
	if !f.busy(time.Now()) {
		t.Fatal("unanswered command 3 not counted")
	}
	f.answered([]byte(`{"id":3,"result":{}}`))
	if f.busy(time.Now()) {
		t.Fatal("answered command still counted")
	}
}
