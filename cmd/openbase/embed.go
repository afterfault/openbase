// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const embedUsage = `usage: openbase embed token SESSION_ID [--control] [--ttl 15m] [--json]

Mints a scoped embed token for one session: the viewer URL and the activity
events URL an app embeds to show the live browser. A view token (the
default) watches and reads events; --control also lets the person take
control and give it back. Tokens carry no API key and no CDP URL. Revoke
every token of a session with POST /v1/x/sessions/ID/links/revoke. See
docs/embed.md`

type embedTokenOut struct {
	SessionID   string    `json:"sessionId"`
	Scope       string    `json:"scope"`
	Token       string    `json:"token"`
	ViewerURL   string    `json:"viewerUrl"`
	EventsURL   string    `json:"eventsUrl"`
	EventsWSURL string    `json:"eventsWsUrl"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

func embedCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 2 || args[0] != "token" || strings.HasPrefix(args[1], "-") {
		return errors.New(embedUsage)
	}
	f := flag.NewFlagSet("embed token", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	control := f.Bool("control", false, "allow taking control")
	ttl := f.Duration("ttl", 15*time.Minute, "how long the token works")
	asJSON := f.Bool("json", false, "print JSON")
	if err := f.Parse(args[2:]); err != nil || f.NArg() != 0 {
		return errors.New(embedUsage)
	}
	if *ttl < 30*time.Second || *ttl > 24*time.Hour || *ttl%time.Second != 0 {
		return errors.New("--ttl must be whole seconds from 30s to 24h")
	}
	scope := "view"
	if *control {
		scope = "control"
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	body := fmt.Sprintf(`{"scope":%q,"ttlSeconds":%d}`, scope, int(ttl.Seconds()))
	var t embedTokenOut
	if err := c.Send(ctx, http.MethodPost, "/v1/x/sessions/"+url.PathEscape(args[1])+"/embed-tokens", "application/json", strings.NewReader(body), &t); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(out, t)
	}
	_, err = fmt.Fprintf(out, "Scope:   %s (until %s)\nViewer:  %s\nEvents:  %s\nToken:   %s\n", t.Scope, t.ExpiresAt.Local().Format(time.Kitchen), t.ViewerURL, t.EventsURL, t.Token)
	return err
}
