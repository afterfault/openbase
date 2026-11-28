// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package wsrelay

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type recordTap struct {
	mu       *sync.Mutex
	got      *[][]byte
	buf      bytes.Buffer
	finished bool
}

func (t *recordTap) Write(p []byte) (int, error) { return t.buf.Write(p) }
func (t *recordTap) Finish() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished {
		panic("Finish called twice")
	}
	t.finished = true
	*t.got = append(*t.got, bytes.Clone(t.buf.Bytes()))
}
func (t *recordTap) Abort() {}

// TestCopyRelaysWholeMessages covers the single-frame path (messages up to the
// buffer size) and the streamed path (larger ones), at and around the boundary.
func TestCopyRelaysWholeMessages(t *testing.T) {
	var mu sync.Mutex
	var tapped [][]byte
	observe := func() Tap { return &recordTap{mu: &mu, got: &tapped} }
	endpoint := relayServer(t, echoServer(t), observe)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := Dial(ctx, endpoint, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow() //nolint:errcheck // test teardown
	sizes := []int{0, 1, 140, 32<<10 - 1, 32 << 10, 32<<10 + 1, 100 << 10, 3 << 20}
	var want [][]byte
	for _, n := range sizes {
		msg := []byte(strings.Repeat("abcdefghij", n/10+1)[:n])
		if err := c.Write(ctx, websocket.MessageText, msg); err != nil {
			t.Fatalf("write %d: %v", n, err)
		}
		kind, got, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("read %d: %v", n, err)
		}
		if kind != websocket.MessageText || !bytes.Equal(got, msg) {
			t.Fatalf("size %d: got kind %v, %d bytes", n, kind, len(got))
		}
		want = append(want, msg, msg) // tapped going out and coming back
	}
	bin := []byte{0, 1, 2, 255}
	if err := c.Write(ctx, websocket.MessageBinary, bin); err != nil {
		t.Fatal(err)
	}
	if kind, got, err := c.Read(ctx); err != nil || kind != websocket.MessageBinary || !bytes.Equal(got, bin) {
		t.Fatalf("binary: kind %v, %v, %v", kind, got, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(tapped) != len(want) {
		t.Fatalf("tap finished %d messages, want %d (binary must not be tapped)", len(tapped), len(want))
	}
	for i := range want {
		if !bytes.Equal(tapped[i], want[i]) {
			t.Fatalf("tapped message %d: %d bytes, want %d", i, len(tapped[i]), len(want[i]))
		}
	}
}

// TestCopyReportsSourceFailure checks the return value tells a closed source
// from a failed destination.
func TestCopyReportsSourceFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	echo := echoServer(t)
	src, err := Dial(ctx, echo, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := Dial(ctx, echo, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.CloseNow() //nolint:errcheck // test teardown
	_ = src.CloseNow()
	source, err := Copy(ctx, dst, src, nil, nil)
	if !source || err == nil {
		t.Fatalf("closed source: source=%v err=%v", source, err)
	}
	src2, err := Dial(ctx, echo, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer src2.CloseNow() //nolint:errcheck // test teardown
	_ = dst.CloseNow()
	if err := src2.Write(ctx, websocket.MessageText, []byte("x")); err != nil {
		t.Fatal(err)
	}
	source, err = Copy(ctx, dst, src2, nil, nil)
	if source || err == nil {
		t.Fatalf("closed destination: source=%v err=%v", source, err)
	}
}
