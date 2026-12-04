// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"encoding/json"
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

// Call sends one command, to a session ("" for the browser) and waits for
// its reply.
func (r *Raw) Call(ctx context.Context, session, method string, params, out any) error {
	return r.c.call(ctx, session, method, params, out)
}

// Done is closed when the connection ends.
func (r *Raw) Done() <-chan struct{} { return r.c.done }

// Close ends the connection.
func (r *Raw) Close() { r.c.close() }
