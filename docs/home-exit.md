# Home exit

A home exit lets a session that runs on a server (your VPS, your cluster,
Modal) browse from another machine's internet connection: a laptop, a desktop
or a small box at home. Sites the session visits see that machine's address,
not the server's. The machine runs `openbase exit`, which opens one outbound
connection to the control plane; nothing on it listens for connections.

```
browser in the sandbox ──> egress proxy ──> control plane ──TLS──> openbase exit ──> the site
                                                (home machine, outbound only)
```

## Set one up

1. **Create the exit** in the dashboard (project page, **Home exits**, then
   **New exit**) or with the CLI on any machine that has your API key:

   ```sh
   openbase exit create home
   ```

   Both show a pairing code such as `7KQ2-MX4D-9TNB` and the exact command to
   run next. The code works once and expires after 10 minutes; ask for a new
   one with `openbase exit pairing-code home` or the dashboard.

2. **Pair the home machine** (install the CLI there first):

   ```sh
   openbase exit pair 7KQ2-MX4D-9TNB --url https://openbase.example.com
   ```

   Pairing binds the machine to that one exit in that one project and gives it
   its own credential, kept in `~/.openbase/exit/exit.json` (readable only by
   you). Your API key never goes to the home machine. If the control plane
   uses a private certificate authority, pass it with `--ca FILE`.

3. **Keep it running** as a background service, started at login and
   restarted if it fails:

   ```sh
   openbase exit install
   ```

   | System | What `install` sets up |
   |---|---|
   | macOS | A launchd agent, `~/Library/LaunchAgents/com.afterfault.openbase.exit.plist` |
   | Linux | A systemd user unit, `~/.config/systemd/user/openbase-exit.service`. Run `loginctl enable-linger` once to keep it running while you are logged out. |
   | Windows | A scheduled task, "OpenBase home exit", that starts at your logon |

   None of them needs administrator rights. `openbase exit run` runs the exit
   in the foreground instead, and `openbase exit uninstall` removes the
   service.

4. **Use it from a session:**

   ```json
   POST /v1/sessions
   {"egress": {"exit": "home"}}
   ```

   To send every session an agent creates through the exit, start the MCP
   bridge with it: `openbase mcp --exit home`, or set `OPENBASE_EXIT=home`
   in the MCP server's environment. A `session_create` call that names its
   own exit or proxies keeps them. This works for clients that start
   `openbase mcp` themselves (stdio); a client that connects to `/mcp` over
   HTTP has to pass `options.egress.exit` in its own calls.

   `egress.exit` names an exit of the session's own project; an unknown name
   returns `400`. It can be combined with `allowedDomains` and navigation
   policies, which still apply, but not with `proxies`. The MCP
   `session_create` tool (in `options`) and a function's
   `sessionCreateParams` take the same field.

## What it carries, and what it refuses

The exit carries the browser's web traffic for sessions of its own project
that chose it, and nothing else. It is not an open proxy:

- **Only chosen sessions.** Every connection is checked at the control
  plane: the session must be running, authenticated, in the exit's project,
  and created with this exit. Sessions of other projects, and sessions of the
  same project that did not choose it, are refused before anything reaches
  the home machine.
- **Only public internet addresses.** The home machine resolves each name
  itself and refuses private and LAN ranges (`10/8`, `172.16/12`,
  `192.168/16`, `100.64/10`, IPv6 unique local), loopback and its own
  `localhost`, link-local and cloud metadata addresses (`169.254.169.254`),
  multicast, the subnets of its own network interfaces, its home's IPv6
  network, and its home's public addresses (which reach the router). If any
  address a name resolves to is
  refused, the name is refused. The address is checked again at the moment of
  connecting, so a name that changes its answer between the check and the
  connection (DNS rebinding) is refused too.
- **Your router stays out of reach.** Hairpin NAT turns a connection to a
  home's own public address into one to the router, its admin page and its
  port forwards. So the exit learns its public addresses for itself: when it
  connects, and every few minutes after, it asks the control plane which
  address it sees, once over IPv4 and once over IPv6, and refuses both, and
  the address its control connection comes from. Until the first answer
  arrives (a few seconds after connecting) it carries nothing. If the
  control plane cannot be reached over IPv4, the exit prints a warning.
  When a reverse proxy or load balancer sits in front of the control plane,
  set `OPENBASE_TRUSTED_PROXIES` (see [configuration.md](configuration.md))
  so the control plane reports the home's address and not the proxy's.
- **The whole home IPv6 network.** A home is usually given a block of IPv6
  networks (a /56, split into /64s for the main, guest and IoT networks),
  and its devices have public IPv6 addresses. Around each of the machine's
  own public IPv6 addresses, and its home's public IPv6 address, the exit
  refuses the /64 and the enclosing /56, whatever the interface reports (a
  DHCPv6 address shows as a single /128). If your provider gives a /48 or a
  /60, set it with `openbase exit run --ipv6-home-prefix 48`, or
  `"ipv6HomePrefix": 48` in the exit's `exit.json` (from 32 to 64).
- **Only web ports:** 80 and 443.
- **Only the browser.** Developer tunnels (`openbase tunnel`) and the
  control plane's own traffic do not use the exit.

A refused connection fails in the browser and is recorded as a navigation
violation (see [navigation-policies.md](navigation-policies.md)).

## When the exit is offline: no fallback

A session with a home exit never connects from the server's address. If the
exit is offline, paused, deleted, over its connection cap, or refuses a
destination, the connection fails, the page shows a short OpenBase error
(for example `OpenBase: home exit "home" is offline`), and the session gets a
navigation violation of kind `exit` with the reason. The session keeps
running; pages load again once the exit is back. Over MCP, `navigate` answers
`net::ERR_TUNNEL_CONNECTION_FAILED` with the exit's name and how to go on. To
browse from the server's address instead, create a session with
`egress.exit: "none"`; it also overrides the bridge's `--exit` default, and no
exit can be named `none`.

The server itself never falls back. The stdio bridge started with `--exit`,
usually on the exit's own machine, loads a page on that machine's browser only
when the server reports the exit as offline (not connected). It never does so
when the exit is paused or refused the address, and it holds those pages to the
exit's rules: ports 80 and 443, no private or local addresses (see
[mcp.md](mcp.md#when-the-server-stops-answering)).

## Caps, usage and pausing

Each exit has a connection cap (default 64 open at once, up to 1024) and a
bandwidth cap (default 4 MiB/s, both directions together; `0` for none). Set
them when creating the exit or later:

```sh
openbase exit update home --max-connections 32 --max-bytes-per-sec 2097152
```

The home machine can lower them further for itself with
`openbase exit run --max-connections N --max-bytes-per-sec N`; the lower value
wins.

The dashboard and `openbase exit list` show whether the exit is online, the
address it connects from, open connections, and per session the bytes sent and
received, connections and refusals. On the home machine, `openbase exit status`
shows the same for that machine.

To stop carrying traffic for a while:

- from anywhere: `openbase exit update home --pause` (`--resume` to undo), or
  the dashboard's **Pause** button;
- on the home machine: `openbase exit pause` and `openbase exit resume`.

Either pause closes the connections already open (an HTTP/2 connection or a
WebSocket would otherwise keep carrying requests) and refuses every new one,
with the reason shown to the session.

## Revoking

`openbase exit delete home` (or **Delete** in the dashboard) revokes the
credential at once: the home machine is disconnected, stops for good, and its
service does not restart it. Creating a new pairing code and pairing a
different machine also revokes the old machine's credential, once the new
code is used. `openbase exit unpair` on the home machine removes its local
credential and service.

## Security details

- **Pairing.** Codes are 12 characters (about 60 bits), single use, valid 10
  minutes, and redeemed atomically; the control plane stores only their
  SHA-256 digest. The credential is 32 random bytes, sent only in the
  `Authorization` header and stored only as a digest on the server.
- **The connection.** The exit dials out over TLS (plain HTTP only to a
  control plane on the same machine). At pairing it records the public keys
  of the certificate chain it verified, and from then on accepts only a
  chain that is valid and contains one of those keys, so a certificate from
  another authority is refused even if the machine trusts it. If you change
  the control plane's certificate authority or key, pair again.
- **Isolation.** Each session connection is its own stream, opened by the
  exit with a single-use secret and checked against the exit's credential.
  The exit sees only the destination `host:port` and the bytes; it never
  sees API keys, and a session cannot address anything on the home network.
- **Names, not addresses.** The session's proxy sends names to the exit
  unresolved, so the home machine's resolver answers them.
- **The credential file.** `exit.json` holds the exit's credential. It is
  readable by its owner only: mode 0600 in a 0700 folder on Linux and macOS,
  and on Windows an explicit access list that grants the current user alone
  and inherits nothing from the parent folder.
- **Pairing attempts.** A pairing code takes at most 20 wrong attempts a
  minute. The limit is counted per code, not per address, so clients behind
  one proxy or one NAT do not lock each other out.
- **Session images.** A session that chooses an exit starts only on a
  session image that carries exits: the agent lists its capabilities in an
  `OpenBase-Agent-Capabilities` header, and a create on an older image, or
  a warm sandbox from one, is refused with
  `this server's session image does not support home exits` instead of
  browsing from the server's address. That agent also refuses egress
  settings it does not understand for an exit session.
- **Forks.** A live fork (`POST /v1/sessions/{id}/fork`) uses the same
  exit as its source. A session with an exit cannot be checkpointed, so it
  has no checkpoint forks: a fork restored from a checkpoint is given new
  settings after the restore, and nothing would keep it on the exit.

## API

All routes take the project's API key (`X-BB-API-Key`).

| Route | Does |
|---|---|
| `GET /v1/x/exits` | List the project's exits, with status and usage |
| `POST /v1/x/exits` | `{"name", "maxConnections"?, "maxBytesPerSec"?}`; answers `201` with the exit and its `pairingCode` |
| `GET /v1/x/exits/{id}` | One exit |
| `PATCH /v1/x/exits/{id}` | `{"paused"?, "maxConnections"?, "maxBytesPerSec"?}` |
| `POST /v1/x/exits/{id}/pairing-code` | A new pairing code |
| `DELETE /v1/x/exits/{id}` | Delete the exit and revoke its credential |

Names are lowercase letters, digits and hyphens, up to 63 characters, unique
within the project.

## Performance

Measured on one machine (`go test -run '^$' -bench Exit ./internal/exit/`,
loopback, Intel Xeon Platinum 8280): opening a connection through the exit and
getting the first response took 2.0 ms against 0.3 ms direct; a request on a
connection already open took 0.23 ms against 0.09 ms. Over a real network
the round trip between the control plane and the home machine dominates:
expect each new connection to add about one such round trip, and each request
to add the time from the control plane to the home machine and back.

## Limits

- One control plane replica serves exits: run the control plane with a single
  replica when sessions use home exits. Usage counters start over when the
  control plane restarts.
- Navigation-policy checks that resolve names do so on the server; the
  connection itself is resolved and made by the home machine.
- The Windows task runs while you are logged on.

## For contributors: the upstream-egress interface

The session's egress proxy reaches the internet through an `upstream`
(`internal/agent/exit.go`):

```go
type upstream interface {
	Dial(ctx context.Context, addr string) (net.Conn, error)
}
```

The proxy applies the session's policy (allowed domains, navigation policy,
private-network refusal of address literals) before it calls `Dial`, with a
canonical `host:port` whose name is not resolved. The upstream decides only
how the bytes leave, and must never fall back to a direct dial: when it
returns an error, the connection fails. The home exit is one upstream; other
ways out can implement the same interface.
<!-- TODO: link docs/stealth.md here once it exists. -->

### Short drops

A home exit on a laptop loses its connection now and then: the machine sleeps, switches network, or answers a ping late under memory pressure. Both sides allow three late pings in a row before they drop the connection (a closed connection still ends it at once), and the exit reconnects within seconds. A page load that starts while an exit that was online in the last two minutes is reconnecting waits up to 10 seconds for it instead of failing with `ERR_TUNNEL_CONNECTION_FAILED`.

### Sessions the MCP server starts by itself

The default exit also covers the sessions the MCP server starts without a
`session_create` call (`navigate` with no session open, or a replacement for a
session that ended): the bridge sends it in the `X-OpenBase-Exit` header on
every request, and those sessions use it. An MCP client that connects over
HTTP without the bridge can send the same header. A `session_create` that
names its own exit or proxies still wins.
