// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fakeCDP answers every CDP command with one result that has the fields the
// driver reads, and can drop its connections as if the session ended.
type fakeCDP struct {
	srv   *httptest.Server
	mu    sync.Mutex
	conns []*websocket.Conn
}

func newFakeCDP(t *testing.T) *fakeCDP {
	t.Helper()
	f := &fakeCDP{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		f.mu.Lock()
		f.conns = append(f.conns, c)
		f.mu.Unlock()
		result := json.RawMessage(`{"sessionId":"S1","targetId":"T1","targetInfos":[{"targetId":"T1","type":"page","url":"about:blank"}]}`)
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				return
			}
			var m struct {
				ID int64 `json:"id"`
			}
			if json.Unmarshal(data, &m) != nil {
				return
			}
			out, _ := json.Marshal(map[string]any{"id": m.ID, "result": result})
			if c.Write(context.Background(), websocket.MessageText, out) != nil {
				return
			}
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// end drops every connection, as when the session's container stops.
func (f *fakeCDP) end() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns {
		_ = c.CloseNow()
	}
}

func TestDriverFreesConnectionWhenSessionEnds(t *testing.T) {
	f := newFakeCDP(t)
	endpoint := "ws" + strings.TrimPrefix(f.srv.URL, "http")
	d := NewDriver(func(context.Context, string) (string, string, error) { return endpoint, "token", nil }, nil)
	defer d.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	b, err := d.Get(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := d.Get(ctx, "s1"); err != nil || again != b || d.cached() != 1 {
		t.Fatalf("second Get: %v, same %v, cached %d", err, again == b, d.cached())
	}
	f.end()
	deadline := time.Now().Add(5 * time.Second)
	for d.cached() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the connection of an ended session is still cached")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if b.Alive() {
		t.Fatal("the ended connection reports alive")
	}
}

func TestLogsAndRequestsReturnTheirCursor(t *testing.T) {
	b := &Browser{seq: 7, logs: []LogEntry{{Seq: 2, Level: "log"}, {Seq: 5, Level: "error"}, {Seq: 6, Level: "log"}},
		requests: []*Request{{Seq: 3, Tab: "t1"}, {Seq: 7, Tab: "t1"}}}
	logs, next := b.Logs(2, map[string]bool{"error": true}, 10)
	if len(logs) != 1 || logs[0].Seq != 5 || next != 7 {
		t.Fatalf("logs %+v next %d", logs, next)
	}
	reqs, next := b.Requests(NetworkFilter{After: 3})
	if len(reqs) != 1 || reqs[0].Seq != 7 || next != 7 {
		t.Fatalf("requests %+v next %d", reqs, next)
	}
	if _, next := b.Logs(next, nil, 10); next != 7 {
		t.Fatalf("cursor moved without new entries: %d", next)
	}
}
