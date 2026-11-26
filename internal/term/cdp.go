// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package term

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/coder/websocket"
)

// Event is a CDP event received from the page.
type Event struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type reply struct {
	Result json.RawMessage
	Err    error
}

// Conn is a CDP connection to one page through the live-view relay.
type Conn struct {
	ws      *websocket.Conn
	mu      sync.Mutex
	next    int64
	pending map[int64]chan reply
	events  chan Event
	done    chan struct{}
	err     error
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// Dial opens the relay socket. The connection stays open until Close or until
// the server ends it; Done is closed then.
func Dial(ctx context.Context, url string) (*Conn, error) {
	ws, res, err := websocket.Dial(ctx, url, nil)
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	if err != nil {
		if res != nil && (res.StatusCode == 404 || res.StatusCode == 409 || res.StatusCode == 401) {
			return nil, ErrEnded
		}
		return nil, err
	}
	ws.SetReadLimit(64 << 20)
	rctx, cancel := context.WithCancel(context.Background())
	c := &Conn{ws: ws, pending: map[int64]chan reply{}, events: make(chan Event, 64), done: make(chan struct{}), cancel: cancel}
	c.wg.Go(func() { c.read(rctx) })
	return c, nil
}

func (c *Conn) read(ctx context.Context) {
	var err error
	defer func() {
		c.mu.Lock()
		c.err = err
		for id, ch := range c.pending {
			ch <- reply{Err: err}
			delete(c.pending, id)
		}
		c.mu.Unlock()
		close(c.done)
	}()
	for {
		var data []byte
		_, data, err = c.ws.Read(ctx)
		if err != nil {
			return
		}
		var msg struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.Method != "" {
			select {
			case c.events <- Event{Method: msg.Method, Params: msg.Params}:
			case <-ctx.Done():
				err = ctx.Err()
				return
			}
			continue
		}
		c.mu.Lock()
		ch := c.pending[msg.ID]
		delete(c.pending, msg.ID)
		c.mu.Unlock()
		if ch != nil {
			r := reply{Result: msg.Result}
			if msg.Error != nil {
				r.Err = errors.New(msg.Error.Message)
			}
			ch <- r
		}
	}
}

// Events delivers page events in order.
func (c *Conn) Events() <-chan Event { return c.events }

// Done is closed when the connection ends.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Call sends a command and waits for its result, decoded into dst when non-nil.
func (c *Conn) Call(ctx context.Context, method string, params any, dst any) error {
	ch, err := c.send(ctx, method, params, true)
	if err != nil {
		return err
	}
	select {
	case r := <-ch:
		if r.Err != nil {
			return fmt.Errorf("%s: %w", method, r.Err)
		}
		if dst != nil {
			return json.Unmarshal(r.Result, dst)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Send sends a command without waiting for its result.
func (c *Conn) Send(ctx context.Context, method string, params any) error {
	_, err := c.send(ctx, method, params, false)
	return err
}

func (c *Conn) send(ctx context.Context, method string, params any, wait bool) (chan reply, error) {
	if params == nil {
		params = struct{}{}
	}
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return nil, c.err
	}
	c.next++
	id := c.next
	var ch chan reply
	if wait {
		ch = make(chan reply, 1)
		c.pending[id] = ch
	}
	c.mu.Unlock()
	data, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	if err := c.ws.Write(ctx, websocket.MessageText, data); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}
	return ch, nil
}

// Close ends the connection at once and waits for its reader. It skips the
// close handshake, which can wait up to 10 s on a stalled network and would
// freeze tab switches and quitting.
func (c *Conn) Close() {
	c.cancel()
	_ = c.ws.CloseNow()
	c.wg.Wait()
}
