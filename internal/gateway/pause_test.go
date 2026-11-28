// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/coder/websocket"
)

type waker struct {
	mu    sync.Mutex
	wakes []string
}

func (w *waker) ClientConnected(string, string)                               {}
func (w *waker) ClientDisconnected(string, string, contract.DisconnectReason) {}
func (w *waker) WakeSession(id string) {
	w.mu.Lock()
	w.wakes = append(w.wakes, id)
	w.mu.Unlock()
}
func (w *waker) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.wakes)
}

// A paused session is woken by a new connection and by a client message,
// at most every 250 ms, and only while it is paused; the message itself
// still reaches the agent.
func TestPausedSessionWakes(t *testing.T) {
	token, key := rand.Text(), rand.Text()
	got := make(chan string, 16)
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			_, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			got <- string(b)
		}
	}))
	defer agent.Close()
	var paused bool
	obs := &waker{}
	g := New(Options{Observer: obs, Directory: resolveFunc(func(_ context.Context, k string) (contract.SessionTarget, error) {
		if k != key {
			return contract.SessionTarget{}, contract.ErrUnauthorized
		}
		return contract.SessionTarget{SessionID: "one", AgentURL: agent.URL, AgentToken: token, Paused: paused}, nil
	})})
	server := httptest.NewServer(g)
	defer server.Close()
	addr := "ws" + strings.TrimPrefix(server.URL, "http") + "/devtools/browser/x?signingKey=" + key
	dial := func() *websocket.Conn {
		c, _, err := websocket.Dial(t.Context(), addr, nil) //nolint:bodyclose // Dial owns the response body.
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	send := func(c *websocket.Conn, msg string) {
		t.Helper()
		if err := c.Write(t.Context(), websocket.MessageText, []byte(msg)); err != nil {
			t.Fatal(err)
		}
		select {
		case m := <-got:
			if m != msg {
				t.Fatalf("agent got %q", m)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("message not relayed")
		}
	}

	c := dial()
	send(c, `{"id":1}`)
	if obs.count() != 0 {
		t.Fatal("woke a running session")
	}
	g.SetPaused("one", true, time.Time{})
	send(c, `{"id":2}`)
	send(c, `{"id":3}`) // within 250 ms: no second wake
	if n := obs.count(); n != 1 {
		t.Fatalf("%d wakes, want 1", n)
	}
	time.Sleep(300 * time.Millisecond)
	send(c, `{"id":4}`)
	if n := obs.count(); n != 2 {
		t.Fatalf("%d wakes, want 2", n)
	}
	g.SetPaused("one", false, time.Time{})
	time.Sleep(300 * time.Millisecond)
	send(c, `{"id":5}`)
	if n := obs.count(); n != 2 {
		t.Fatalf("woke a resumed session: %d", n)
	}
	_ = c.CloseNow()

	// A new connection to a session the store shows paused wakes it, even
	// when this replica's gateway was not told.
	paused = true
	time.Sleep(300 * time.Millisecond)
	c = dial()
	defer func() { _ = c.CloseNow() }()
	send(c, `{"id":6}`)
	if n := obs.count(); n != 3 {
		t.Fatalf("%d wakes after a dial to a paused session, want 3", n)
	}
	if obs.wakes[2] != "one" {
		t.Fatal("woke the wrong session")
	}
}

// A pause announced after this replica relayed a client message wakes the
// session: the message may not have reached the agent before it froze,
// whichever replica the session runs on. A message older than the owner's
// decision does not.
func TestPauseAfterRelayedMessageWakes(t *testing.T) {
	obs := &waker{}
	g := New(Options{Observer: obs})
	g.clientMessage("raced", g.pauseOf("raced"))
	g.SetPaused("raced", true, time.Now())
	if n := obs.count(); n != 1 {
		t.Fatalf("message relayed as the owner paused: %d wakes, want 1", n)
	}
	g.clientMessage("quiet", g.pauseOf("quiet"))
	g.SetPaused("quiet", true, time.Now().Add(10*time.Second))
	g.SetPaused("resumed", true, time.Time{})
	if n := obs.count(); n != 1 {
		t.Fatalf("woke a session quiet since before the pause: %d wakes", n)
	}
	// And after the pause is known here, the next message wakes it.
	g.clientMessage("quiet", g.pauseOf("quiet"))
	if n := obs.count(); n != 2 {
		t.Fatalf("message to a paused session: %d wakes, want 2", n)
	}
}
