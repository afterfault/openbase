// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package wsrelay

import (
	"bufio"
	"context"
	"crypto/sha1" //nolint:gosec // RFC 6455 handshake, not a security use
	"encoding/base64"
	"encoding/binary"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// truncatingPeer accepts one WebSocket client, sends a text frame header
// announcing size bytes, sends only 37 of them and drops the connection.
func truncatingPeer(t *testing.T, size uint64) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close() //nolint:errcheck // test peer
		req, err := http.ReadRequest(bufio.NewReader(c))
		if err != nil {
			return
		}
		h := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) //nolint:gosec // RFC 6455
		_, _ = c.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
			base64.StdEncoding.EncodeToString(h[:]) + "\r\n\r\n"))
		frame := []byte{0x81, 127}
		frame = binary.BigEndian.AppendUint64(frame, size)
		frame = append(frame, []byte(strings.Repeat("x", 37))...)
		_, _ = c.Write(frame)
		time.Sleep(50 * time.Millisecond)
	}()
	return "ws://" + ln.Addr().String()
}

// TestCopyDropsTruncatedMessage: a peer whose connection drops mid-message
// must not have the received prefix forwarded (or tapped) as a whole message.
func TestCopyDropsTruncatedMessage(t *testing.T) {
	for _, size := range []uint64{1000, 1 << 20} {
		got := make(chan []byte, 4)
		sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow() //nolint:errcheck // test teardown
			for {
				_, msg, err := c.Read(r.Context())
				if err != nil {
					close(got)
					return
				}
				got <- msg
			}
		}))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		src, err := Dial(ctx, truncatingPeer(t, size), "", nil)
		if err != nil {
			t.Fatal(err)
		}
		src.SetReadLimit(ReadLimit)
		dst, err := Dial(ctx, "ws"+strings.TrimPrefix(sink.URL, "http"), "", nil)
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var tapped [][]byte
		fromSource, err := Copy(ctx, dst, src, nil, func() Tap { return &recordTap{mu: &mu, got: &tapped} })
		if !fromSource || err == nil {
			t.Fatalf("announced %d: Copy returned %v, %v; want a source failure", size, fromSource, err)
		}
		_ = dst.Close(websocket.StatusNormalClosure, "")
		for msg := range got {
			t.Fatalf("truncated message forwarded as complete: %d of %d bytes", len(msg), size)
		}
		mu.Lock()
		if len(tapped) != 0 {
			t.Fatalf("truncated message tapped as complete: %d bytes", len(tapped[0]))
		}
		mu.Unlock()
		cancel()
		sink.Close()
	}
}
