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

// TestProgressOpenWhileMessageIsPartWay: while the source has begun a
// message and not finished it, Progress says so, so the gateway does not
// take the source's missed pongs for a dead connection. It closes once the
// message is forwarded.
func TestProgressOpenWhileMessageIsPartWay(t *testing.T) {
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
			if p.Open() {
				t.Fatal("progress open before any message")
			}
			w, err := srcClient.Writer(ctx, websocket.MessageText)
			if err != nil {
				t.Fatal(err)
			}
			// More than the relay's 32 KiB buffer, so the copy path starts
			// streaming fragments before the message ends.
			piece := strings.Repeat("x", 100<<10)
			if _, err = w.Write([]byte(piece)); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for !p.Open() {
				if time.Now().After(deadline) {
					t.Fatal("progress never opened for a message part way through")
				}
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(300 * time.Millisecond)
			if !p.Open() {
				t.Fatal("progress closed while the message was part way through")
			}
			if _, err = w.Write([]byte(piece)); err != nil {
				t.Fatal(err)
			}
			if err = w.Close(); err != nil {
				t.Fatal(err)
			}
			_, got, err := dstPeer.Read(ctx)
			if err != nil || len(got) != 2*len(piece) {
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
