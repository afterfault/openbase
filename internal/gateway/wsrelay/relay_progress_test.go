// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package wsrelay

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// TestProgressOpenWhileDestinationIsSlow: while the destination is not
// taking a message the source has begun, Progress says the message is part
// way through, so the gateway does not take the source's missed pongs for a
// dead connection. It closes once the message is forwarded.
func TestProgressOpenWhileDestinationIsSlow(t *testing.T) {
	for name, run := range map[string]func(ctx context.Context, dst, src *websocket.Conn, p *Progress) (bool, error){
		"copy": func(ctx context.Context, dst, src *websocket.Conn, p *Progress) (bool, error) {
			return CopyTracked(ctx, dst, src, nil, nil, p)
		},
		"filter": func(ctx context.Context, dst, src *websocket.Conn, p *Progress) (bool, error) {
			return FilterCopyTracked(ctx, dst, src, nil, nil, func(m []byte) ([]byte, []byte) { return m, nil }, nil, p)
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			srcClient, src := pair(t)
			dst, dstPeer := pair(t)
			var p Progress
			go func() { _, _ = run(ctx, dst, src, &p) }()
			// 4 MiB, more than the socket buffers hold: the relay blocks
			// writing it while dstPeer does not read.
			big := strings.Repeat("x", 4<<20)
			go func() { _ = srcClient.Write(ctx, websocket.MessageText, []byte(big)) }()
			deadline := time.Now().Add(10 * time.Second)
			for !p.Open() {
				if time.Now().After(deadline) {
					t.Fatal("progress never opened for a message in flight")
				}
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(300 * time.Millisecond)
			if !p.Open() {
				t.Fatal("progress closed while the destination had not taken the message")
			}
			_, got, err := dstPeer.Read(ctx)
			if err != nil || len(got) != len(big) {
				t.Fatalf("forwarded %d bytes, %v", len(got), err)
			}
			for p.Open() {
				if time.Now().After(deadline) {
					t.Fatal("progress still open after the message was forwarded")
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}
