// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package gateway

import (
	"context"
	"sync"
	"sync/atomic"

	"time"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/coder/websocket"
)

func (g *Gateway) bridge(parent context.Context, c *connection, pause *pauseState, session, path string, client, up *websocket.Conn, secrets []string, filter wsrelay.Filter, oversize wsrelay.Oversize, owners func() *ownerTap) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var workers sync.WaitGroup
	c.touch()
	var fromClient, fromBrowser func() wsrelay.Tap
	if g.opts.Logs != nil {
		logs := newJournal(session, path, &g.logs, secrets, g.sessionCookies(session))
		fromClient, fromBrowser = logs.tap(true), logs.tap(false)
		defer logs.flush()
	}
	if owners != nil {
		journal := fromBrowser
		fromBrowser = func() wsrelay.Tap {
			if journal == nil {
				return owners()
			}
			return bothTaps{journal(), owners()}
		}
	}
	// A client message to a paused session is written to the frozen
	// agent's socket, where it waits, and wakes the session.
	// sent counts reads from the client, so a ping it cannot answer while it
	// is still sending a large message is not taken for a dead connection.
	// progress says whether a client message is part way through: then a
	// missed pong is expected, since the client is still sending, or we are
	// not reading it because the browser is slow to take the message. The
	// idle timeout still ends a client that stops sending.
	var sent atomic.Int64
	var progress wsrelay.Progress
	fromClientActivity := func() {
		sent.Add(1)
		c.touch()
		g.clientMessage(session, pause)
	}
	workers.Go(func() {
		var source bool
		if filter != nil {
			source, _ = wsrelay.FilterCopyTracked(ctx, up, client, fromClientActivity, fromClient, filter, oversize, &progress)
		} else {
			source, _ = wsrelay.CopyTracked(ctx, up, client, fromClientActivity, fromClient, &progress)
		}
		if source {
			c.stop(contract.DisconnectClientClosed)
		} else {
			c.stop(contract.DisconnectUpstreamError)
		}
	})
	workers.Go(func() {
		source, _ := wsrelay.Copy(ctx, client, up, c.touch, fromBrowser)
		if source {
			c.stop(contract.DisconnectUpstreamError)
		} else {
			c.stop(contract.DisconnectClientClosed)
		}
	})
	ping := func(conn *websocket.Conn, failure contract.DisconnectReason, frozen bool, sending *atomic.Int64, midMessage *wsrelay.Progress) {
		tick := time.NewTicker(30 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				// A frozen agent answers nothing until it is thawed; that is
				// not a dead connection.
				if frozen && pause.paused.Load() {
					continue
				}
				gen := pause.gen.Load()
				var before int64
				if sending != nil {
					before = sending.Load()
				}
				probe, stop := context.WithTimeout(ctx, 10*time.Second)
				err := conn.Ping(probe)
				stop()
				// A client reads its pong only between messages: one still
				// sending us data during the probe is alive.
				if err != nil && sending != nil && (sending.Load() != before || midMessage.Open()) && ctx.Err() == nil {
					continue
				}
				if err != nil && frozen && (pause.paused.Load() || pause.gen.Load() != gen) && ctx.Err() == nil {
					continue
				}
				if err != nil {
					c.stop(failure)
					return
				}
			}
		}
	}
	workers.Go(func() { ping(client, contract.DisconnectClientClosed, false, &sent, &progress) })
	workers.Go(func() { ping(up, contract.DisconnectUpstreamError, true, nil, nil) })
	idle := time.NewTimer(g.opts.IdleTimeout)
	defer idle.Stop()
	for {
		select {
		case <-idle.C:
			remaining := g.opts.IdleTimeout - (time.Since(c.started) - time.Duration(c.activity.Load()))
			if remaining <= 0 {
				c.stop(contract.DisconnectIdleTimeout)
			} else {
				idle.Reset(remaining)
			}
		case <-ctx.Done():
			c.stop(contract.DisconnectClientClosed)
		case <-c.done:
			// Send 1001 before canceling the read context, which closes the transport.
			_ = client.Close(websocket.StatusGoingAway, string(c.reason))
			cancel()
			_ = up.CloseNow()
			workers.Wait()
			return
		}
	}
}
