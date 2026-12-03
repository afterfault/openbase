// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/afterfault/openbase/internal/store"
)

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
	if k.s.d.Sessions != nil {
		name, _ = k.s.d.Sessions.SessionExit(ctx, r.ID)
	}
	if name == "" {
		return fmt.Errorf("%s\nthe session's network exit (the proxy its traffic goes through) could not reach the site. "+
			"If the session was created with proxies, check them, or create a session without proxies (session_create) and navigate again", msg)
	}
	state := "offline, or it refused the address"
	if k.s.d.DB != nil {
		if e, gerr := k.s.d.DB.ExitByName(ctx, k.c.project.ID, name); gerr == nil && e.Paused {
			state = "paused"
		}
	}
	return fmt.Errorf("%s\nthis session's traffic leaves through home exit %q, which is unreachable (%s). "+
		"Start or resume that exit (openbase exit on its machine) and navigate again, or create a session that browses from the server's own address: "+
		"session_create with options {\"egress\": {\"exit\": \"none\"}}", msg, name, state)
}
