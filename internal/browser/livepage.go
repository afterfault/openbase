// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
)

// LivePage is a person's connection to one page of a session browser: it
// streams the page's screen and makes the person's input calls. It talks to
// the page's own CDP socket on the session agent, the one the live viewer
// relays to, so it never counts as a client of the session.
type LivePage struct {
	c     atomic.Pointer[conn]
	frame func(jpeg []byte, info FrameInfo)
}

// DialLivePage connects to a page's CDP socket and starts its screencast:
// frame gets each frame (JPEG, at most maxWidth wide) on the connection's
// read loop, so it must not block.
func DialLivePage(ctx context.Context, endpoint, token string, maxWidth int, frame func(jpeg []byte, info FrameInfo)) (*LivePage, error) {
	p := &LivePage{frame: frame}
	c, err := dial(ctx, endpoint, token, p.event)
	if err != nil {
		return nil, err
	}
	p.c.Store(c)
	if err := c.call(ctx, "", "Page.startScreencast", map[string]any{"format": "jpeg", "quality": liveQuality, "maxWidth": maxWidth, "maxHeight": maxWidth * 2}, nil); err != nil {
		c.close()
		return nil, err
	}
	return p, nil
}

func (p *LivePage) event(e event) {
	if e.method != "Page.screencastFrame" {
		return
	}
	var f struct {
		Data      []byte    `json:"data"`
		Metadata  frameMeta `json:"metadata"`
		SessionID int64     `json:"sessionId"`
	}
	c := p.c.Load()
	if c == nil || json.Unmarshal(e.params, &f) != nil {
		return
	}
	c.send("", "Page.screencastFrameAck", map[string]any{"sessionId": f.SessionID})
	p.frame(f.Data, FrameInfo{DeviceWidth: f.Metadata.DeviceWidth, DeviceHeight: f.Metadata.DeviceHeight})
}

// Still takes one frame now: for a page that is not changing, whose
// screencast sends nothing.
func (p *LivePage) Still(ctx context.Context, maxWidth int) ([]byte, FrameInfo, error) {
	c := p.c.Load()
	return still(ctx, func(ctx context.Context, method string, params, out any) error {
		return c.call(ctx, "", method, params, out)
	}, maxWidth, 1)
}

// Input makes one of a person's live-view calls on the page.
func (p *LivePage) Input(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
	if !liveInputMethods[method] {
		return nil, fmt.Errorf("%s is not live-view input", method)
	}
	if params == nil {
		params = map[string]any{}
	}
	var out json.RawMessage
	err := p.c.Load().call(ctx, "", method, params, &out)
	return out, err
}

// Done is closed when the connection ends: the page closed, the session
// ended or Close was called.
func (p *LivePage) Done() <-chan struct{} { return p.c.Load().done }

// Close ends the connection.
func (p *LivePage) Close() { p.c.Load().close() }
