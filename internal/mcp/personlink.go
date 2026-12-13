// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"context"
	"net"
	"net/url"
	"os"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/desktop"
)

// personLinkTools return a link for a person to open: the first line of
// their result.
var personLinkTools = map[string]bool{"handoff": true, "account_connect": true}

// openLinksOff is OPENBASE_OPEN_LINKS=off (or 0): the bridge leaves the
// links in its results and opens none in this machine's browser.
var openLinksOff = func() bool {
	v := strings.TrimSpace(os.Getenv("OPENBASE_OPEN_LINKS"))
	return strings.EqualFold(v, "off") || v == "0" || strings.EqualFold(v, "false")
}

// openLink opens a link in this machine's browser; tests replace it.
var openLink = desktop.Open

// personLink fixes up a server's person link in a bridge result and, on a
// machine with a screen, opens it there, since the person most likely sits at
// the machine running the agent:
//   - a loopback link (a server whose OPENBASE_PUBLIC_URL is left at its
//     default, reached through a tunnel or a port mapping) can only work on
//     this machine through the address the bridge itself uses, so it is
//     rewritten to that address;
//   - the result then says the link is open, and still asks the agent to show
//     it, for a person who is elsewhere.
func personLink(ctx context.Context, base, name string, res *sdk.CallToolResult) {
	if res == nil || res.IsError || !personLinkTools[name] || len(res.Content) == 0 {
		return
	}
	tc, ok := res.Content[0].(*sdk.TextContent)
	if !ok {
		return
	}
	first, rest, _ := strings.Cut(tc.Text, "\n")
	link := strings.TrimSpace(first)
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.ContainsAny(link, " \t") {
		return
	}
	if b, err := url.Parse(base); err == nil && loopbackHost(u.Hostname()) && (b.Scheme == "http" || b.Scheme == "https") && b.Host != "" && !strings.EqualFold(b.Host, u.Host) {
		u.Scheme, u.Host = b.Scheme, b.Host
		u.Path = strings.TrimSuffix(b.Path, "/") + u.Path
		link = u.String()
		tc.Text = link + "\n" + rest
	}
	if openLinksOff() || !desktop.Present() {
		return
	}
	if openLink(ctx, link) == nil {
		res.Content = append(res.Content, &sdk.TextContent{Text: "The link is also open in the default browser of the machine this agent runs on. Still show it in your reply: the person may be elsewhere."})
	}
}

// loopbackHost reports a host name that means this machine.
func loopbackHost(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
