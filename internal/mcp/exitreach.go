// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/store"
)

// ExitLinks reports which home exits are connected to this server.
type ExitLinks interface {
	Connected(exitID string) bool
}

// exitStateMeta is the _meta key of a navigate error that the session's home
// exit caused: {"name": the exit, "state": exitOffline, exitPaused or
// exitConnected}. A bridge started with that exit, on the exit's machine,
// loads the page there instead only when the state is exitOffline (docs/mcp.md):
// a paused exit, or one that refused the address or could not reach it,
// refused on purpose.
const exitStateMeta = "openbase/homeExit"

const (
	exitOffline   = "offline"   // not connected to this server
	exitPaused    = "paused"    // paused from the server
	exitConnected = "connected" // connected: it refused the address, or could not reach it
)

// exitFailure is a navigation a home exit did not carry, and its state.
type exitFailure struct {
	err         error
	name, state string
}

func (e *exitFailure) Error() string { return e.err.Error() }
func (e *exitFailure) Unwrap() error { return e.err }

// exitMeta is the result metadata for an error a home exit caused, or nil.
func exitMeta(err error) sdk.Meta {
	var xf *exitFailure
	if !errors.As(err, &xf) {
		return nil
	}
	return sdk.Meta{exitStateMeta: map[string]any{"name": xf.name, "state": xf.state}}
}

// unreachable explains a navigation the session's network exit could not
// carry (net::ERR_TUNNEL_CONNECTION_FAILED, ERR_PROXY_CONNECTION_FAILED):
// which exit the session uses and how to carry on. Other errors pass.
func (k *call) unreachable(ctx context.Context, r store.Session, err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if !strings.Contains(msg, "ERR_TUNNEL_CONNECTION_FAILED") && !strings.Contains(msg, "ERR_PROXY_CONNECTION_FAILED") {
		return err
	}
	name := ""
	switch {
	case k.s.sessionExit != nil:
		name, _ = k.s.sessionExit(ctx, r.ID)
	case k.s.d.Sessions != nil:
		name, _ = k.s.d.Sessions.SessionExit(ctx, r.ID)
	}
	if name == "" {
		return fmt.Errorf("%s\nthe session's network exit (the proxy its traffic goes through) could not reach the site. "+
			"If the session was created with proxies, check them, or create a session without proxies (session_create) and navigate again", msg)
	}
	byName := k.s.exitByName
	if byName == nil && k.s.d.DB != nil {
		byName = k.s.d.DB.ExitByName
	}
	state, why := "", "offline, or it refused the address"
	if byName != nil {
		if e, gerr := byName(ctx, k.c.project.ID, name); gerr == nil {
			switch {
			case e.Paused:
				state, why = exitPaused, "paused"
			case k.s.d.Exits == nil:
			case k.s.d.Exits.Connected(e.ID):
				state, why = exitConnected, "it is connected, but refused the address or could not reach it"
			default:
				state, why = exitOffline, "offline: it is not connected to the OpenBase server"
			}
		}
	}
	out := fmt.Errorf("%s\nthis session's traffic leaves through home exit %q, which is unreachable (%s). "+
		"Start or resume that exit (openbase exit on its machine) and navigate again, or create a session that browses from the server's own address: "+
		"session_create with options {\"egress\": {\"exit\": \"none\"}}", msg, name, why)
	if state == "" {
		return out
	}
	return &exitFailure{err: out, name: name, state: state}
}
