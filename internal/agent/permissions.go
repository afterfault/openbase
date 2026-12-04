// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

// grants makes the session's permission grants. Chromium drops a grant
// when the DevTools connection that made it closes, so the agent makes
// them on a connection of its own that lasts as long as the session, and
// makes them again on a new one when Chromium has restarted.
type grants struct {
	mu       sync.Mutex
	conn     *websocket.Conn
	endpoint string
	next     int
	// made are the grants in force, in order.
	made []map[string]any
}

// do makes one Browser.grantPermissions (params) or, with params nil,
// Browser.resetPermissions for browserContext ("" for the default).
func (g *grants) do(ctx context.Context, endpoint string, params map[string]any, browserContext string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	method, args := "Browser.grantPermissions", params
	if params == nil {
		method, args = "Browser.resetPermissions", map[string]any{}
		if browserContext != "" {
			args["browserContextId"] = browserContext
		}
	}
	var err error
	for attempt := range 2 {
		if g.conn == nil || g.endpoint != endpoint || attempt == 1 {
			if err = g.connect(ctx, endpoint); err != nil {
				return err
			}
		}
		g.next++
		if err = call(ctx, g.conn, g.next, method, args, nil); err == nil || ctx.Err() != nil {
			break
		}
		if !g.closed(ctx) {
			// Chromium answered: the grant itself was refused.
			return err
		}
	}
	if err != nil {
		return err
	}
	if params != nil {
		g.made = append(g.made, params)
		return nil
	}
	kept := g.made[:0]
	for _, m := range g.made {
		if id, _ := m["browserContextId"].(string); id != browserContext {
			kept = append(kept, m)
		}
	}
	g.made = kept
	return nil
}

// connect opens a new connection to Chromium and makes the grants in force again.
func (g *grants) connect(ctx context.Context, endpoint string) error {
	if g.conn != nil {
		_ = g.conn.CloseNow()
		g.conn = nil
	}
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		return err
	}
	conn.SetReadLimit(1 << 20)
	g.conn, g.endpoint = conn, endpoint
	for _, m := range g.made {
		g.next++
		// A grant for a browser context that has since closed fails; the
		// others still apply.
		_ = call(ctx, conn, g.next, "Browser.grantPermissions", m, nil)
	}
	return nil
}

// closed reports whether the connection is gone, as opposed to Chromium
// refusing a command on it.
func (g *grants) closed(ctx context.Context) bool {
	ping, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return g.conn.Ping(ping) != nil
}

// permissions grants a page origin browser permissions (POST, a
// contract.PermissionGrant), or resets every grant of a browser context
// (DELETE). A page of the origin then gets the camera or microphone without
// a prompt.
func (s *api) permissions(w http.ResponseWriter, r *http.Request) {
	v := s.ready.Load()
	if v == nil {
		wsrelay.HTTPError(w, http.StatusServiceUnavailable, "Chromium unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var err error
	switch r.Method {
	case http.MethodPost:
		var g contract.PermissionGrant
		if json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&g) != nil {
			wsrelay.HTTPError(w, 400, "the body must be a JSON permission grant")
			return
		}
		if g, err = g.Normalize(); err != nil {
			wsrelay.HTTPError(w, 400, err.Error())
			return
		}
		params := map[string]any{"origin": g.Origin, "permissions": g.Permissions}
		if g.BrowserContextID != "" {
			params["browserContextId"] = g.BrowserContextID
		}
		err = s.grants.do(ctx, v.Endpoint, params, "")
	case http.MethodDelete:
		err = s.grants.do(ctx, v.Endpoint, nil, r.URL.Query().Get("browserContextId"))
	default:
		wsrelay.HTTPError(w, 405, "POST or DELETE required")
		return
	}
	if err != nil {
		wsrelay.HTTPError(w, http.StatusBadRequest, "Chromium refused the permissions: check the browser context id")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
