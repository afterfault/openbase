// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/coder/websocket"
)

// event is a CDP event; SessionID names the attached target it came from.
type event struct {
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
	SessionID string          `json:"sessionId"`
}

type reply struct {
	result json.RawMessage
	err    error
}

// conn is a browser-level CDP connection with flattened target sessions.
// Events go to onEvent, called on the reader goroutine in arrival order; it
// must not block or call the connection.
type conn struct {
	ws      *websocket.Conn
	mu      sync.Mutex
	next    int64
	pending map[int64]chan reply
	err     error
	onEvent func(event)
	done    chan struct{}
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// dial opens url through client, the same one the run's API calls use, so a
// caller that reaches OpenBase by another address reaches its sessions too.
func dial(ctx context.Context, client *http.Client, url string, onEvent func(event)) (*conn, error) {
	ws, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: client})
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	if err != nil {
		if res != nil {
			return nil, fmt.Errorf("the gateway answered HTTP %d", res.StatusCode)
		}
		// The error can quote the URL, and the URL holds the signing key.
		return nil, errors.New("could not connect to the session over CDP")
	}
	ws.SetReadLimit(64 << 20)
	rctx, cancel := context.WithCancel(context.Background())
	c := &conn{ws: ws, pending: map[int64]chan reply{}, onEvent: onEvent, done: make(chan struct{}), cancel: cancel}
	c.wg.Go(func() { c.read(rctx) })
	return c, nil
}

func (c *conn) read(ctx context.Context) {
	defer func() {
		c.mu.Lock()
		c.err = errors.New("the browser connection closed")
		for id, ch := range c.pending {
			ch <- reply{err: c.err}
			delete(c.pending, id)
		}
		c.mu.Unlock()
		close(c.done)
	}()
	for {
		_, data, err := c.ws.Read(ctx)
		if err != nil {
			return
		}
		var msg struct {
			ID        int64           `json:"id"`
			Method    string          `json:"method"`
			Params    json.RawMessage `json:"params"`
			SessionID string          `json:"sessionId"`
			Result    json.RawMessage `json:"result"`
			Error     *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.Method != "" {
			if c.onEvent != nil {
				c.onEvent(event{Method: msg.Method, Params: msg.Params, SessionID: msg.SessionID})
			}
			continue
		}
		c.mu.Lock()
		ch := c.pending[msg.ID]
		delete(c.pending, msg.ID)
		c.mu.Unlock()
		if ch != nil {
			r := reply{result: msg.Result}
			if msg.Error != nil {
				r.err = errors.New(msg.Error.Message)
			}
			ch <- r
		}
	}
}

// call sends method to the browser (session "") or an attached target and
// waits for its result, decoded into dst when non-nil.
func (c *conn) call(ctx context.Context, session, method string, params, dst any) error {
	if params == nil {
		params = struct{}{}
	}
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return err
	}
	c.next++
	id := c.next
	ch := make(chan reply, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	msg := map[string]any{"id": id, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if err = c.ws.Write(ctx, websocket.MessageText, data); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("%s: %w", method, err)
	}
	select {
	case r := <-ch:
		if r.err != nil {
			return fmt.Errorf("%s: %w", method, r.err)
		}
		if dst != nil {
			return json.Unmarshal(r.result, dst)
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("%s: %w", method, ctx.Err())
	}
}

func (c *conn) close() {
	c.cancel()
	_ = c.ws.CloseNow()
	c.wg.Wait()
}
