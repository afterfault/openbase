package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fakeChromium answers every CDP command and records Browser.setDownloadBehavior calls.
type fakeChromium struct {
	mu    sync.Mutex
	calls []map[string]any
}

func (f *fakeChromium) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeChromium) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow() //nolint:errcheck // test
	for {
		_, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var msg struct {
			ID     int            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(data, &msg) != nil {
			return
		}
		if msg.Method == "Browser.setDownloadBehavior" {
			f.mu.Lock()
			f.calls = append(f.calls, msg.Params)
			f.mu.Unlock()
		}
		reply, _ := json.Marshal(map[string]any{"id": msg.ID, "result": map[string]any{}})
		if conn.Write(r.Context(), websocket.MessageText, reply) != nil {
			return
		}
	}
}

func waitCalls(t *testing.T, f *fakeChromium, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for f.count() < want {
		if time.Now().After(deadline) {
			t.Fatalf("setDownloadBehavior called %d times, want %d", f.count(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func startGuard(t *testing.T) (*downloadGuard, *fakeChromium, string) {
	t.Helper()
	fake := &fakeChromium{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	endpoint := "ws" + strings.TrimPrefix(srv.URL, "http")
	g := newDownloadGuard("/tmp/openbase-x/downloads", slog.New(slog.DiscardHandler))
	g.settle = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := g.start(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	return g, fake, endpoint
}

func TestDownloadGuardAppliesAllowAtStart(t *testing.T) {
	_, fake, _ := startGuard(t)
	if fake.count() != 1 {
		t.Fatalf("calls %d", fake.count())
	}
	got := fake.calls[0]
	if got["behavior"] != "allow" || got["downloadPath"] != "/tmp/openbase-x/downloads" {
		t.Fatalf("params %v", got)
	}
}

func TestDownloadGuardRestoresAfterLastClient(t *testing.T) {
	g, fake, _ := startGuard(t)
	g.opened()
	g.opened()
	g.closed()
	time.Sleep(80 * time.Millisecond)
	if fake.count() != 1 {
		t.Fatal("re-applied while a client was still connected")
	}
	g.closed()
	waitCalls(t, fake, 3) // once after the settle delay, once more after a slow teardown
}

func TestDownloadGuardSkipsWhenAClientReturns(t *testing.T) {
	g, fake, _ := startGuard(t)
	g.opened()
	g.closed()
	g.opened() // a new client arrives before the settle delay ends
	time.Sleep(80 * time.Millisecond)
	if fake.count() != 1 {
		t.Fatalf("re-applied over a connected client (%d calls)", fake.count())
	}
}

func TestProxyRestoresDownloadBehavior(t *testing.T) {
	g, fake, endpoint := startGuard(t)
	a := &api{downloads: g}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.proxy(w, r, endpoint, nil)
	}))
	defer front.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(front.URL, "http"), nil) //nolint:bodyclose // test
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Write(ctx, websocket.MessageText, []byte(`{"id":7,"method":"Browser.setDownloadBehavior","params":{"behavior":"deny"}}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := client.Read(ctx); err != nil {
		t.Fatal(err)
	}
	_ = client.Close(websocket.StatusNormalClosure, "")
	waitCalls(t, fake, 4) // start, the client's own call, then two restores
	last := fake.calls[len(fake.calls)-1]
	if last["behavior"] != "allow" {
		t.Fatalf("last behavior %v", last)
	}
}
