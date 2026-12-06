// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"testing"
	"time"
)

func feedTone(ms int, amp float64) []byte {
	n := 16 * ms
	out := make([]byte, 2*n)
	for i := range n {
		binary.LittleEndian.PutUint16(out[2*i:], uint16(int16(amp*math.Sin(2*math.Pi*1000*float64(i)/16000)))) // #nosec G115 -- a sample's bits
	}
	return out
}

func TestMicFeedQueue(t *testing.T) {
	f := newMicFeed(16000)
	chunk := f.bytes(micFeedChunk)
	if chunk != 320 {
		t.Fatalf("10 ms at 16000 Hz is %d bytes", chunk)
	}
	// A message may end in the middle of a sample.
	_ = f.push(t.Context(), []byte{1, 2, 3})
	_ = f.push(t.Context(), []byte{4})
	if got := f.take(chunk); string(got) != string([]byte{1, 2, 3, 4}) {
		t.Fatalf("take %v", got)
	}
	_ = f.push(t.Context(), feedTone(100, 10000))
	if f.queuedMS() != 100 {
		t.Fatalf("queued %d ms", f.queuedMS())
	}
	f.clear()
	if f.queuedMS() != 0 || len(f.take(chunk)) != 0 {
		t.Fatal("clear left audio queued")
	}
}

// Silence written in place of late audio is repaid by skipping as much
// quiet audio, never loud audio, and only while the client is streaming.
func TestMicFeedDebt(t *testing.T) {
	chunk := 320
	f := newMicFeed(16000)
	_ = f.push(t.Context(), feedTone(50, 10000))
	f.take(5 * chunk)
	f.owe(30 * time.Millisecond) // the client's next audio was late
	_ = f.push(t.Context(), append(make([]byte, 50*32), feedTone(50, 10000)...))
	f.take(chunk)
	if f.queuedMS() != 60 {
		t.Fatalf("after repaying 30 ms of debt and taking 10 ms of 100: %d ms queued", f.queuedMS())
	}

	f = newMicFeed(16000)
	_ = f.push(t.Context(), feedTone(50, 10000))
	f.owe(30 * time.Millisecond)
	f.take(chunk)
	if f.queuedMS() != 40 {
		t.Fatalf("loud audio was skipped: %d ms queued", f.queuedMS())
	}

	f = newMicFeed(16000)
	f.lastPush = time.Now().Add(-time.Second) // the client went quiet
	f.owe(30 * time.Millisecond)
	_ = f.push(t.Context(), make([]byte, 50*32))
	f.take(chunk)
	if f.queuedMS() != 40 {
		t.Fatalf("silence after the client went quiet was owed: %d ms queued", f.queuedMS())
	}
}

func TestMicFeedLimit(t *testing.T) {
	f := newMicFeed(8000)
	full := make([]byte, f.bytes(micFeedLimit))
	if err := f.push(t.Context(), full); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := f.push(ctx, []byte{0, 0}); err == nil {
		t.Fatal("a push over the limit did not wait")
	}
	done := make(chan error, 1)
	go func() { done <- f.push(t.Context(), []byte{0, 0}) }()
	f.take(320)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a push did not resume when the queue shrank")
	}
}

// When playback stalls (a busy host: the audio server played silence while
// pacat was late), the feed must not keep writing on the clock: that audio
// would wait in pacat's pipe for good and the delay would grow with every
// stall. It writes only micFeedLead ahead of what pacat read, and owes the
// lost time, so quiet audio repays it.
func TestMicFeedPacesOnPlayback(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close() //nolint:errcheck // teardown
	player := &micPlayer{in: pw}
	f := newMicFeed(16000)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.run(ctx, player)
	}()
	defer func() { cancel(); <-done; _ = pw.Close() }()
	// The client streams in real time throughout.
	pushing, stopPush := context.WithCancel(t.Context())
	defer stopPush()
	go func() {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for pushing.Err() == nil {
			_ = f.push(pushing, make([]byte, 640))
			select {
			case <-pushing.Done():
			case <-tick.C:
			}
		}
	}()
	buf := make([]byte, 320)
	play := func(d time.Duration) {
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			_, _ = pr.Read(buf)
		}
	}
	play(300 * time.Millisecond)
	time.Sleep(400 * time.Millisecond) // playback stalls
	unread, err := (&micPlayer{in: pr}).unread()
	if err != nil {
		t.Fatal(err)
	}
	if limit := f.bytes(micFeedLead + 2*micFeedChunk); unread > limit {
		t.Fatalf("%d bytes waited in the pipe after a stall; at most %d may", unread, limit)
	}
	f.mu.Lock()
	debt := f.debt
	f.mu.Unlock()
	if debt < 300*time.Millisecond {
		t.Fatalf("a 400 ms playback stall left %v owed", debt)
	}
	// The client's audio is quiet, so the debt is repaid at once.
	play(100 * time.Millisecond)
	if q := f.queuedMS(); q > 100 {
		t.Fatalf("%d ms still queued after the stall was repaid", q)
	}
}
