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

// A tab this client opens is usually attached first by target discovery
// (Target.targetCreated arrives before Target.createTarget answers). Its
// renderer is new, so on a busy machine it can take longer than
// enableTimeout to answer Page.enable. That is a slow tab, not a dead one:
// check_page must not report it as a page that crashed while loading.
func TestNewTabAttachedByDiscoveryGetsTheLongerDeadline(t *testing.T) {
	slow := enableTimeout + time.Second
	discovered := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		var wmu sync.Mutex
		send := func(v any) {
			out, _ := json.Marshal(v)
			wmu.Lock()
			defer wmu.Unlock()
			_ = c.Write(context.Background(), websocket.MessageText, out)
		}
		reply := func(id int64, result string) {
			send(map[string]any{"id": id, "result": json.RawMessage(result)})
		}
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				return
			}
			var m struct {
				ID        int64           `json:"id"`
				Method    string          `json:"method"`
				SessionID string          `json:"sessionId"`
				Params    json.RawMessage `json:"params"`
			}
			if json.Unmarshal(data, &m) != nil {
				return
			}
			switch {
			case m.Method == "Target.getTargets":
				reply(m.ID, `{"targetInfos":[{"targetId":"T1","type":"page","url":"about:blank"}]}`)
			case m.Method == "Target.attachToTarget":
				var p struct{ TargetID string }
				_ = json.Unmarshal(m.Params, &p)
				if p.TargetID == "T2" {
					once.Do(func() { close(discovered) })
				}
				reply(m.ID, `{"sessionId":"S-`+p.TargetID+`"}`)
			case m.Method == "Target.createBrowserContext":
				reply(m.ID, `{"browserContextId":"C2"}`)
			case m.Method == "Target.createTarget":
				// Like Chromium: the event first, then the answer, which
				// here waits until discovery has attached the target.
				send(map[string]any{"method": "Target.targetCreated", "params": map[string]any{
					"targetInfo": map[string]any{"targetId": "T2", "type": "page", "url": "about:blank", "browserContextId": "C2"}}})
				go func(id int64) {
					select {
					case <-discovered:
					case <-time.After(5 * time.Second):
						t.Error("target discovery did not attach the new tab")
					}
					reply(id, `{"targetId":"T2"}`)
				}(m.ID)
			case m.Method == "Page.enable" && m.SessionID == "S-T2":
				go func(id int64) {
					time.Sleep(slow) // a new renderer on a busy machine
					reply(id, `{}`)
				}(m.ID)
			case m.Method == "Runtime.evaluate":
				reply(m.ID, `{"result":{"type":"string","value":"complete"}}`)
			default:
				reply(m.ID, `{}`)
			}
		}
	}))
	t.Cleanup(srv.Close)
	endpoint := "ws" + strings.TrimPrefix(srv.URL, "http")
	d := NewDriver(func(context.Context, string) (string, string, error) { return endpoint, "token", nil }, nil)
	defer d.Close()
	ctx, cancel := context.WithTimeout(t.Context(), createdEnableTimeout+20*time.Second)
	defer cancel()
	b, err := d.Get(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	tab, _, dispose, err := b.scratchTab(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer dispose()
	select {
	case <-tab.ready:
	case <-ctx.Done():
		t.Fatal("the new tab was never enabled")
	}
	b.mu.Lock()
	crashed, unenabled := tab.crashed, tab.unenabled
	b.mu.Unlock()
	if crashed != "" || unenabled {
		t.Fatalf("a tab whose new renderer answered after %s was marked crashed: %q", slow, crashed)
	}
}
