// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
)

// A client that stops reading gets the oldest frames dropped: no more than
// the queue and one window of frames wait for it, the dropped field counts
// what it missed, and text messages still arrive.
func TestRelayAudioStreamDropsForASlowClient(t *testing.T) {
	const total = 600
	var reached atomic.Uint32
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow() //nolint:errcheck // teardown
		ctx := c.CloseRead(r.Context())
		for seq := range uint32(total) {
			f := make([]byte, contract.AudioFrameHeader+640)
			binary.LittleEndian.PutUint32(f, seq)
			if c.Write(ctx, websocket.MessageBinary, f) != nil {
				return
			}
			reached.Store(seq)
			if seq == total/2 {
				_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"pong"}`))
			}
			time.Sleep(2 * time.Millisecond) // ten times real time
		}
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"end"}`))
		<-ctx.Done()
	}))
	defer agent.Close()
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up, _, err := websocket.Dial(r.Context(), "ws"+strings.TrimPrefix(agent.URL, "http"), nil) //nolint:bodyclose // Dial owns the response body.
		if err != nil {
			t.Error(err)
			return
		}
		defer up.CloseNow() //nolint:errcheck // teardown
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow() //nolint:errcheck // teardown
		relayAudioStream(r.Context(), c, up, contract.AudioStreamParams{Rate: 16000, FrameMS: 20, QueueMS: 200})
	}))
	defer relay.Close()

	c, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(relay.URL, "http"), nil) //nolint:bodyclose // Dial owns the response body.
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()      //nolint:errcheck // teardown
	time.Sleep(time.Second) // the client reads nothing for a second
	resumed := reached.Load()
	var got, texts, stale int
	var last uint32
	for {
		typ, data, err := c.Read(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if typ == websocket.MessageText {
			texts++
			if string(data) == `{"type":"end"}` {
				break
			}
			continue
		}
		seq, dropped := binary.LittleEndian.Uint32(data), binary.LittleEndian.Uint32(data[4:])
		if dropped != seq-uint32(got) { // #nosec G115 -- a test count
			t.Fatalf("frame %d says %d dropped after %d delivered", seq, dropped, got)
		}
		got++
		last = max(last, seq)
		if seq <= resumed {
			stale++
		}
	}
	t.Logf("%d of the %d frames sent while the client paused for a second were delivered; %d of %d in all", stale, resumed+1, got, total)
	// Text messages may overtake the frames still waiting: the queue and a
	// window, as below.
	if texts != 2 || last < total-30 {
		t.Fatalf("texts %d, last frame %d", texts, last)
	}
	// At most the queue (10 frames) and a window (200 ms + round trip +
	// 100 ms: about 15) may wait for the client.
	if stale > 30 || resumed < 100 {
		t.Fatalf("%d of %d frames from the pause delivered", stale, resumed+1)
	}
}

// The agent plays out what a client sent only when the client closed the
// stream: a client that vanished must not leave its audio playing.
func TestRelayAudioStreamClose(t *testing.T) {
	for _, tc := range []struct {
		name  string
		close func(*websocket.Conn)
		want  websocket.StatusCode
	}{
		{"closed", func(c *websocket.Conn) { _ = c.Close(websocket.StatusNormalClosure, "") }, websocket.StatusNormalClosure},
		{"closed going away", func(c *websocket.Conn) { _ = c.Close(websocket.StatusGoingAway, "") }, websocket.StatusNormalClosure},
		{"dropped", func(c *websocket.Conn) { _ = c.CloseNow() }, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ended := make(chan websocket.StatusCode, 1)
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer c.CloseNow() //nolint:errcheck // teardown
				for {
					if _, _, err := c.Read(r.Context()); err != nil {
						ended <- websocket.CloseStatus(err)
						return
					}
				}
			}))
			defer agent.Close()
			relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				up, _, err := websocket.Dial(r.Context(), "ws"+strings.TrimPrefix(agent.URL, "http"), nil) //nolint:bodyclose // Dial owns the response body.
				if err != nil {
					t.Error(err)
					return
				}
				defer up.CloseNow() //nolint:errcheck // teardown
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer c.CloseNow() //nolint:errcheck // teardown
				relayAudioStream(r.Context(), c, up, contract.AudioStreamParams{Rate: 16000, FrameMS: 20, QueueMS: 200})
			}))
			defer relay.Close()
			c, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(relay.URL, "http"), nil) //nolint:bodyclose // Dial owns the response body.
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Write(t.Context(), websocket.MessageBinary, make([]byte, 640)); err != nil {
				t.Fatal(err)
			}
			tc.close(c)
			select {
			case got := <-ended:
				if got != tc.want {
					t.Fatalf("the agent saw close status %d, want %d", got, tc.want)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the agent's socket stayed open")
			}
		})
	}
}

func TestParseAudioStream(t *testing.T) {
	p, err := contract.ParseAudioStream(map[string][]string{})
	if err != nil || p != (contract.AudioStreamParams{Rate: 48000, FrameMS: 20, QueueMS: 200}) {
		t.Fatalf("defaults %+v %v", p, err)
	}
	p, err = contract.ParseAudioStream(map[string][]string{"rate": {"16000"}, "frameMs": {"10"}, "queueMs": {"10"}})
	if err != nil || p != (contract.AudioStreamParams{Rate: 16000, FrameMS: 10, QueueMS: 10}) {
		t.Fatalf("%+v %v", p, err)
	}
	for _, q := range []map[string][]string{{"rate": {"44100"}}, {"frameMs": {"30"}}, {"frameMs": {"x"}}, {"queueMs": {"19"}}, {"queueMs": {"2001"}}, {"queueMs": {"-1"}}} {
		if _, err := contract.ParseAudioStream(q); err == nil {
			t.Errorf("%v accepted", q)
		}
	}
}
