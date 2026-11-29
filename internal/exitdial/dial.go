// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package exitdial is the session agent's side of a home exit (package
// exit): it opens one connection through the session's exit. It is apart
// from package exit so the agent does not link the control plane's store.
package exitdial

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/coder/websocket"
)

// answerTimeout bounds how long the control plane waits for the exit to
// accept a connection (exit.pairTimeout).
const answerTimeout = 10 * time.Second

// DialError is the control plane's refusal of a connection through a home
// exit: offline, paused, refused by the exit's destination checks.
type DialError struct {
	Status  int
	Message string
}

func (e *DialError) Error() string { return e.Message }

// Dial opens a connection to target (host:port) through the session's home
// exit, for the session agent's egress proxy. control is the control plane's
// internal base URL; the session's agent identity authenticates. The
// connection lives until it is closed or life ends; ctx bounds the dial.
func Dial(ctx, life context.Context, control *url.URL, sessionID, token, target string) (net.Conn, error) {
	if control == nil {
		return nil, &DialError{Status: http.StatusServiceUnavailable, Message: "home exit unavailable: the session has no control plane address"}
	}
	u := *control
	u.Scheme = map[string]string{"http": "ws", "https": "wss", "ws": "ws", "wss": "wss"}[u.Scheme]
	u.Path, u.RawPath, u.Fragment = "/internal/v1/sessions/"+url.PathEscape(sessionID)+"/exit", "", ""
	u.RawQuery = url.Values{"target": {target}}.Encode()
	endpoint := u.String()
	dctx, cancel := context.WithTimeout(ctx, wsrelay.HandshakeTimeout(endpoint)+answerTimeout)
	defer cancel()
	h := http.Header{}
	h.Set("Authorization", "Bearer "+token)
	ws, resp, err := websocket.Dial(dctx, endpoint, &websocket.DialOptions{HTTPClient: wsrelay.PrivateHTTP, HTTPHeader: h}) //nolint:bodyclose // closed below
	if err != nil {
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			var b []byte
			if resp.Body != nil {
				b, _ = io.ReadAll(io.LimitReader(resp.Body, 1024))
				_ = resp.Body.Close()
			}
			return nil, &DialError{Status: resp.StatusCode, Message: message(resp.StatusCode, b)}
		}
		if errors.Is(err, context.Canceled) && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &DialError{Status: http.StatusBadGateway, Message: "home exit unavailable: the control plane did not answer"}
	}
	ws.SetReadLimit(1 << 20)
	return websocket.NetConn(life, ws, websocket.MessageBinary), nil
}

// message reads the message of an error envelope.
func message(code int, b []byte) string {
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &e) == nil && e.Message != "" {
		return e.Message
	}
	return "home exit unavailable: HTTP " + strconv.Itoa(code)
}
