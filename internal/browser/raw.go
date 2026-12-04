// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
)

// Raw is a bare CDP connection, for a client that drives the browser
// itself: local mode's safe-action interceptor. Its events go to the
// handler given to DialRaw, on the read loop: a handler must not wait for
// a reply.
type Raw struct{ c *conn }

// DialRaw connects to a CDP endpoint (a WebSocket URL, or one a registered
// StreamDialer matches).
func DialRaw(ctx context.Context, endpoint string, events func(session, method string, params json.RawMessage)) (*Raw, error) {
	var fn func(event)
	if events != nil {
		fn = func(e event) { events(e.session, e.method, e.params) }
	}
	c, err := dial(ctx, endpoint, "", fn)
	if err != nil {
		return nil, err
	}
	return &Raw{c: c}, nil
}

// RawConn is DialRaw over a connection already open that carries
// NUL-terminated CDP messages each way: the local daemon hands its
// safe-action interceptor one of its own.
func RawConn(nc net.Conn, events func(session, method string, params json.RawMessage)) *Raw {
	var fn func(event)
	if events != nil {
		fn = func(e event) { events(e.session, e.method, e.params) }
	}
	c := &conn{ws: &streamTransport{c: nc, r: bufio.NewReaderSize(nc, 1<<20)}, pending: map[int64]chan reply{}, done: make(chan struct{}), events: fn}
	go c.read() //nolint:gosec // the read loop ends when the connection closes
	return &Raw{c: c}
}

// Call sends one command, to a session ("" for the browser) and waits for
// its reply.
func (r *Raw) Call(ctx context.Context, session, method string, params, out any) error {
	return r.c.call(ctx, session, method, params, out)
}

// Done is closed when the connection ends.
func (r *Raw) Done() <-chan struct{} { return r.c.done }

// Close ends the connection.
func (r *Raw) Close() { r.c.close() }
