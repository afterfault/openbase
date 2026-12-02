// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package wsrelay

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// pair returns the two ends of one WebSocket connection.
func pair(t *testing.T) (client, server *websocket.Conn) {
	t.Helper()
	ch := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ch <- c
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	c, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil) //nolint:bodyclose // Dial owns it
	if err != nil {
		t.Fatal(err)
	}
	c.SetReadLimit(ReadLimit)
	s := <-ch
	s.SetReadLimit(ReadLimit)
	t.Cleanup(func() { _ = c.CloseNow(); _ = s.CloseNow() })
	return c, s
}

func TestFilterCopy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	user, src := pair(t)
	dst, browser := pair(t)
	done := make(chan error, 1)
	go func() {
		_, err := FilterCopy(ctx, dst, src, nil, nil, func(msg []byte) ([]byte, []byte) {
			switch string(msg) {
			case "deny":
				return nil, []byte("refused")
			case "rewrite":
				return []byte("rewritten"), nil
			}
			return msg, nil
		}, nil)
		done <- err
	}()
	read := func(c *websocket.Conn) string {
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, m := range []string{"hello", "deny", "rewrite"} {
		if err := user.Write(ctx, websocket.MessageText, []byte(m)); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(browser); got != "hello" {
		t.Fatal(got)
	}
	if got := read(user); got != "refused" {
		t.Fatal(got)
	}
	if got := read(browser); got != "rewritten" {
		t.Fatal(got)
	}
	// Binary frames (CBOR to Chromium) end the connection.
	_ = user.Write(ctx, websocket.MessageBinary, []byte{0xd8, 0x5a})
	if err := <-done; !errors.Is(err, ErrFiltered) {
		t.Fatalf("binary message: %v", err)
	}
	if _, _, err := user.Read(ctx); websocket.CloseStatus(err) != websocket.StatusUnsupportedData {
		t.Fatalf("close %v", err)
	}
}

// testLimit stands in for FilterLimit: the oversize paths are the same at any
// limit, and 32 MiB messages took over 30 s under -race on a loaded runner.
const testLimit = 256 << 10

func TestFilterCopyLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	user, src := pair(t)
	dst, _ := pair(t)
	done := make(chan error, 1)
	go func() {
		_, err := filterCopy(ctx, dst, src, nil, nil, func(msg []byte) ([]byte, []byte) { return msg, nil }, nil, testLimit, nil)
		done <- err
	}()
	go func() { _ = user.Write(ctx, websocket.MessageText, make([]byte, testLimit+1)) }()
	if err := <-done; !errors.Is(err, ErrFiltered) {
		t.Fatalf("oversized message: %v", err)
	}
}

func TestFilterCopyOversize(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	user, src := pair(t)
	dst, browser := pair(t)
	browser.SetReadLimit(2 * testLimit)
	done := make(chan error, 1)
	go func() {
		_, err := filterCopy(ctx, dst, src, nil, nil, func(msg []byte) ([]byte, []byte) { return msg, nil },
			func() func([]byte) bool { return func(p []byte) bool { return !bytes.Contains(p, []byte("X")) } }, testLimit, nil)
		done <- err
	}()
	// Approved: streamed whole.
	go func() { _ = user.Write(ctx, websocket.MessageText, bytes.Repeat([]byte("a"), testLimit+100)) }()
	_, b, err := browser.Read(ctx)
	if err != nil || len(b) != testLimit+100 {
		t.Fatalf("approved oversize message: %d %v", len(b), err)
	}
	// Refused late: the browser never receives it whole.
	got := make(chan error, 1)
	go func() { _, _, err := browser.Read(ctx); got <- err }()
	go func() {
		_ = user.Write(ctx, websocket.MessageText, append(bytes.Repeat([]byte("a"), testLimit+100), 'X'))
	}()
	if err := <-done; !errors.Is(err, ErrFiltered) {
		t.Fatalf("refused oversize message: %v", err)
	}
	if err := <-got; err == nil {
		t.Fatal("browser received a refused message")
	}
}

func TestHandshakeTimeoutByScheme(t *testing.T) {
	for endpoint, want := range map[string]time.Duration{
		"ws://172.18.0.5:9223/cdp":               LocalHandshake,
		"ws://127.0.0.1:9223/page/1":             LocalHandshake,
		"wss://ta-1-9223-abc.w.modal.host/cdp":   RemoteHandshake,
		"https://ta-1-9223-abc.w.modal.host/cdp": RemoteHandshake,
		"http://172.18.0.5:9223/cdp":             LocalHandshake,
	} {
		if got := HandshakeTimeout(endpoint); got != want {
			t.Errorf("%s: %v, want %v", endpoint, got, want)
		}
	}
}

// TestFilterCopyReportsActivityWhileReading: a client sending one large
// message slowly is reported active while it sends, not only when the
// message is complete, so the gateway's ping does not take it for dead.
func TestFilterCopyReportsActivityWhileReading(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	user, src := pair(t)
	dst, browser := pair(t)
	var seen atomic.Int64
	go func() {
		_, _ = filterCopy(ctx, dst, src, func() { seen.Add(1) }, nil, func(msg []byte) ([]byte, []byte) { return msg, nil }, nil, testLimit, nil)
	}()
	w, err := user.Writer(ctx, websocket.MessageText)
	if err != nil {
		t.Fatal(err)
	}
	piece := bytes.Repeat([]byte("x"), 32<<10)
	for range 3 {
		if _, err := w.Write(piece); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if seen.Load() == 0 {
		t.Fatal("no activity was reported while 96 KiB of a message arrived")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, got, err := browser.Read(ctx); err != nil || len(got) != 3*len(piece) {
		t.Fatalf("forwarded %d bytes: %v", len(got), err)
	}
}
