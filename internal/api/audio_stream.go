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
	// that long, or takes no message for that long.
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
	var wg sync.WaitGroup
	wg.Go(func() {
		defer stop()
		if srcFailed, _ := wsrelay.Copy(ctx, up, client, nil, nil); srcFailed {
			// The client is done: the agent lets what it sent play out.
			_ = up.Close(websocket.StatusNormalClosure, "")
		}
	})
	wg.Go(func() {
		defer stop()
		for {
			typ, data, err := up.Read(ctx)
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
			began := time.Now()
			pctx, cancel := context.WithTimeout(ctx, audioClientTimeout)
			err := client.Ping(pctx)
			cancel()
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
