// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"encoding/binary"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// Flow control of the duplex audio stream toward the client.
const (
	// audioAckEvery is how often the relay pings the client. A WebSocket
	// client answers a ping only after reading every message before it, so
	// each pong says how far the client has read.
	audioAckEvery = 50 * time.Millisecond
	// audioClientTimeout ends a stream whose client answers no ping for
	// that long, or takes no message for that long. A client the relay has
	// stopped reading because the agent's microphone queue is full cannot
	// answer pings: it is not ended while it is still sending.
	audioClientTimeout = 10 * time.Second
	// audioAckSlack is added to queueMs and the round trip to size what may
	// be on its way to the client unread.
	audioAckSlack = 100 * time.Millisecond
)

// relayAudioStream relays a duplex audio stream. What the client sends goes
// to the agent unchanged. Speaker frames from the agent go through a queue
// of queueMs that drops the oldest frame when the client falls behind, and
// no more than queueMs plus a round trip of audio is sent and not yet read
// by the client: operating-system socket buffers along the way never hold
// seconds of stale audio. Each frame's dropped field is rewritten to count
// the frames this relay dropped too. Text messages are never dropped.
func relayAudioStream(ctx context.Context, client, up *websocket.Conn, p contract.AudioStreamParams) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	frames := make(chan []byte, max(1, p.QueueMS/p.FrameMS))
	texts := make(chan []byte, 16)
	var sent, acked atomic.Uint32
	var rtt atomic.Int64
	ack := make(chan struct{}, 1)
	// reads counts messages from the client and progress says whether one
	// is part way through: then a missed pong is expected (the client is
	// still sending, or the agent is slow to take what it sent).
	var reads atomic.Int64
	var progress wsrelay.Progress
	var wg sync.WaitGroup
	wg.Go(func() {
		defer stop()
		srcFailed, err := wsrelay.CopyTracked(ctx, up, client, func() { reads.Add(1) }, nil, &progress)
		if srcFailed && websocket.CloseStatus(err) != -1 {
			// The client closed the stream: the agent lets what it sent
			// play out.
			_ = up.Close(websocket.StatusNormalClosure, "")
			return
		}
		// The client vanished (no close frame, no pong, or a failed write):
		// the agent's socket is dropped and it stops the audio at once.
		_ = up.CloseNow()
	})
	wg.Go(func() {
		defer stop()
		// Only the goroutine above closes up, so the agent learns how the
		// client left; canceling a read would drop the socket first.
		for {
			typ, data, err := up.Read(context.WithoutCancel(ctx))
			if err != nil {
				if ctx.Err() == nil {
					_ = client.Close(websocket.StatusGoingAway, "audio stream ended")
				}
				return
			}
			if typ == websocket.MessageText {
				select {
				case texts <- data:
				case <-ctx.Done():
					return
				}
				continue
			}
			if len(data) < contract.AudioFrameHeader {
				continue
			}
			select {
			case frames <- data:
			default:
				select { // drop the oldest
				case <-frames:
				default:
				}
				frames <- data
			}
		}
	})
	wg.Go(func() {
		defer stop()
		for {
			mark := sent.Load()
			before := reads.Load()
			began := time.Now()
			pctx, cancel := context.WithTimeout(ctx, audioClientTimeout)
			err := client.Ping(pctx)
			cancel()
			if err != nil && ctx.Err() == nil && (reads.Load() != before || progress.Open()) {
				continue
			}
			if err != nil {
				return
			}
			acked.Store(mark)
			rtt.Store(int64(time.Since(began)))
			select {
			case ack <- struct{}{}:
			default:
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(audioAckEvery):
			}
		}
	})
	wg.Go(func() {
		defer stop()
		write := func(typ websocket.MessageType, data []byte) bool {
			wctx, cancel := context.WithTimeout(ctx, audioClientTimeout)
			defer cancel()
			return client.Write(wctx, typ, data) == nil
		}
		for {
			window := (time.Duration(p.QueueMS)*time.Millisecond + time.Duration(rtt.Load()) + audioAckSlack) / (time.Duration(p.FrameMS) * time.Millisecond)
			in := frames
			if sent.Load()-acked.Load() >= uint32(window) { // #nosec G115 -- a few hundred frames
				in = nil // the client is behind: let the queue drop
			}
			select {
			case <-ctx.Done():
				return
			case <-ack:
			case t := <-texts:
				if !write(websocket.MessageText, t) {
					return
				}
			case f := <-in:
				seq := binary.LittleEndian.Uint32(f)
				binary.LittleEndian.PutUint32(f[4:], seq-sent.Load())
				if !write(websocket.MessageBinary, f) {
					return
				}
				sent.Add(1)
			}
		}
	})
	wg.Wait()
}
