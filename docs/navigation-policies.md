# Navigation policies

A navigation policy limits where a session's browser may go and what it may
download. Each project has at most one policy. A session can add an override
when it is created. The override can only narrow the project's policy, never
widen it. Refused requests are recorded as *violations*, which you can read
through the API and see on the dashboard's session page under **Blocked**.

Policies are an OpenBase extension under `/v1/x`. Browserbase has no
equivalent per-project policy API (see `docs/DECISIONS.md`, D-mx49r).

## Policy fields

| Field | Meaning |
| --- | --- |
| `allowedDomains` | When set, the only hosts a page may reach. `example.com` matches the domain and its subdomains, and `*.example.com` matches only subdomains. |
| `blockedDomains` | Hosts that are never reached, with the same matching. |
| `allowedUrls` | When set, the only URLs a request may load. |
| `blockedUrls` | URLs that are never loaded. |
| `downloads` | `allow` (the default) or `block`. |
| `maxDownloadBytes` | When positive, the largest file a download may produce. |

Each list holds at most 500 entries.

An `allowedDomains` entry may not cover a whole public suffix, because it
would allow every site under it: `*.co.uk`, `com`, `*.github.io`,
`*.localhost` and `*.internal` are refused with `400`. List the sites
instead (`app.example.co.uk`, `dev.localhost`). Block lists may be that broad.

**Upgrading:** a project policy saved by an earlier release that holds such
an entry is not changed, but sessions in that project now fail with `409`
and a message that names the entry, until the policy is saved again without
it (`PUT /v1/x/navigation-policy`) or deleted.

Domains are stored in canonical form:

- lower case, without a trailing dot;
- IDNs in punycode, so `münchen.de` is stored as `xn--mnchen-3ya.de`;
- full-width and other compatibility forms folded.

IP addresses are accepted, including the decimal, octal and hex spellings
browsers accept. They are compared as addresses.

URL patterns have the form `scheme://host[:port][/path[?query]]`:

- `*` matches any run of characters in the path and query;
- `*` or `*.domain` can be the host;
- `*` can be the scheme, matching http, https, ws and wss.

Rules the layers below could not enforce are refused with `400` when the
policy is created, never accepted and ignored:

- `ws:` and `wss:` patterns. A browser opens a WebSocket as a tunnel to
  `host:port`, and request interception never pauses WebSocket handshakes,
  so no layer sees a WebSocket's path or scheme. To refuse WebSockets to a
  host, block the whole host, as below.
- `allowedUrls` entries with a scheme other than `*`. A tunnel to
  `host:443` may carry `https` or `wss`, so an allowed `https` host cannot
  be told apart from `wss` on the same host. Use `*://` and, to refuse plain
  `http`, add `http://*` to `blockedUrls`.

A `blockedUrls` entry that covers a whole host (`https://evil.example/*`,
`*://evil.example/*`) refuses every tunnel to that host on the entry's port,
whatever the scheme, so it blocks `wss` there too.

URLs are matched after the browser's own normalisation, plus these steps:

- percent escapes of unreserved characters are decoded;
- dot segments are removed;
- a default port is the same as no port.

There is no separate scheme list. A pattern names its scheme. `file:` pages
are blocked for every session, by the image and by the CDP filter (see below).

A request passes only when every layer allows it. A layer allows a request when:

- the host matches no `blockedDomains` entry;
- when `allowedDomains` is set, the host matches one of its entries;
- the URL matches no `blockedUrls` entry;
- when `allowedUrls` is set, the URL matches one of its entries.

`downloads: "block"` in any layer blocks downloads. The smallest positive
`maxDownloadBytes` of all layers applies.

### Private networks

Private networks are blocked whether or not a policy exists: loopback, RFC 1918,
link-local (cloud metadata), CGNAT, NAT64 and the other special ranges. Only an
operator can open specific ranges, with `OPENBASE_EGRESS_ALLOW`. A policy
cannot do it. An `allowedDomains` entry that resolves to a private address
stays blocked.

## API

All routes use the project's API key.

| Route | Result |
| --- | --- |
| `GET /v1/x/navigation-policy` | `200` with the policy plus `createdAt` and `updatedAt`, or `404` when the project has none. |
| `PUT /v1/x/navigation-policy` | Replaces the policy. `200` with the stored, canonical form; `400` naming the field for invalid input (unknown fields, wrong types, bad patterns, more than one JSON value). |
| `DELETE /v1/x/navigation-policy` | `204`, or `404` when there is none. |
| `GET /v1/x/sessions/{id}/navigation-violations` | `{"violations": [...], "dropped": N}`. |

The project policy is copied into each session when it is created, so changing
it affects only new sessions.

### Session override

Use `browserSettings.navigationPolicy` in `POST /v1/sessions`. It takes the
same fields. Sessions created over MCP get the project policy too.

```json
{
  "browserSettings": {
    "navigationPolicy": {
      "allowedDomains": ["shop.example.com"],
      "downloads": "block"
    }
  }
}
```

Invalid input returns `400` with a message that starts
`browserSettings.navigationPolicy`. The override can only narrow the
project's policy. An `allowedDomains` entry of `*` is rejected rather than
read as "allow everything".

Policies need the egress proxy. A server with `OPENBASE_EGRESS_PROXY=off`
answers `400` for any session that would have a non-empty policy, and for a
non-empty project policy. It never silently drops the policy.

### Violations

Each violation has these fields:

| Field | Meaning |
| --- | --- |
| `at` | When it happened. |
| `kind` | `domain`, `url`, `private_network`, `download`, or `exit` when the session's [home exit](home-exit.md) could not carry a connection. |
| `source` | Which layer refused it: `proxy`, `browser` or `download`. |
| `target` | The refused URL without credentials, query or fragment; `host:port` for a proxy tunnel; or a download's file name. |
| `rule` | The entry that refused it, when one did. |

Limits:

- the agent drops repeats it has not sent yet;
- each session stores at most 1,000 violations, and `dropped` counts the rest;
- violations are deleted with the session's other observability data.

Operators can count violations by kind through the
`api.CountNavigationViolation` hook.

## What is enforced where

Enforcement is split across layers because no single layer sees everything.

| Layer | Enforces | Cannot see |
| --- | --- | --- |
| **Egress proxy** in the session agent | Every connection, browser or not: domain rules, `blockedUrls`/`allowedUrls` entries that cover whole hosts, and private networks. Names are resolved once and the checked address is dialled, so DNS rebinding cannot swap the address. Hosts are canonicalised before matching (case, trailing dot, IDN, numeric IP forms). | Paths inside TLS, so it cannot apply path patterns there. For plain `http` requests it checks the full URL. WebSockets (`ws` and `wss`) reach it as a tunnel to `host:port`, so they get host checks only. |
| **CDP request interception** in the agent | Full URL rules for every request the browser makes, including redirect hops, `<meta>` refresh, script navigation, `fetch`, iframes, dedicated, shared and service workers. The agent attaches to every target as it is created and holds it paused until interception is on; if it cannot enable interception the target is closed. | Requests that never reach the network stack (`data:`, `blob:`, `javascript:`). WebSocket handshakes are never paused, so WebSockets get only the proxy's host checks. |
| **Chromium managed policy** in the image | `file://` URLs are blocked for every session. Speculation-rules prefetch and prerender are off. `<link rel=prefetch>` still fetches, through the proxy and the interception above like any other request. | Not configurable per project. |
| **Gateway and agent CDP filter**, every session | Every URL parameter of every command (`Page.navigate`, `Target.createTarget` and the rest) is decoded and read the way Chromium's URL parser reads it (tabs and newlines removed, leading and trailing controls and spaces trimmed, scheme lower-cased); one that names a `chrome:`, `chrome-untrusted:` or `devtools:` page or a `file:` URL, also behind `view-source:` or `filesystem:`, is refused with a CDP error. Commands that would open a channel the filter cannot see are refused in every session: `Target.exposeDevToolsProtocol`, `Target.openDevTools`, `Target.setRemoteLocations`, `Browser.executeBrowserCommand` and `Extensions.loadUnpacked`, as is `Target.createBrowserContext` with its own `proxyServer` or `proxyBypassList`. Web content cannot navigate to these pages itself. | Not configurable. A managed-policy block of any `chrome:` URL makes Chromium 156 drop its CDP connection, so the image policy cannot do this (see `docs/DECISIONS.md`). |
| **Gateway and agent CDP filter** | Clients cannot switch interception off or around: `Fetch.continueRequest` and `Network.continueInterceptedRequest` that rewrite the URL to a refused one are refused; download-behaviour commands are rewritten to `deny` when downloads are blocked, and pointed at the folder the agent watches when `maxDownloadBytes` is set; the same checks apply inside `Target.sendMessageToTarget`. Commands are decoded in full before any decision (escaped keys and method names included), so padding or escapes cannot hide one. Messages that are not plain JSON objects (duplicate or case-variant keys, binary frames, invalid UTF-8) are refused; binary (CBOR) frames are refused in every session, since the `chrome:` page rule applies to all of them. Client messages over 32 MiB are not parsed whole. A message over 32 MiB that names a command the filter must read (the commands above) is refused. Under URL rules or a download block every such message ends the connection. Otherwise they are streamed to the browser through an incremental JSON tokenizer that decodes every string (keys included, all escapes) and ends the connection, before the browser has the whole message, if the message is not one valid JSON value in UTF-8 or any decoded string contains `chrome:` or `chrome-untrusted:` (case-insensitive, tabs and newlines ignored). The filter runs both in the gateway and on the agent's own CDP endpoint, so clients that connect to the agent directly get it too. | A client's own `Fetch.enable` can still pause and continue requests; the agent's interception runs too and refuses what the policy refuses. |
| **Downloads** | With `downloads: "block"`, Chromium's download behaviour is `deny` and the agent cancels any download that starts. `maxDownloadBytes` cancels a download once it grows past the cap. As a backstop, the collector deletes blocked and oversized files before storing them, for browser contexts whose events the agent does not see. | A file can briefly exist on the session's scratch disk before it is cancelled or deleted; it is never stored or listed. |

Other limits:

- `javascript:` URLs are not blocked image-wide, because automation clients
  use them (see D-mx4sa). Their effects, such as navigations, go through the
  layers above.
- Violations from the gateway's filter are answered with a CDP error to the
  client and are not stored. Violations from the agent (proxy, interception,
  downloads) are stored.
- If the agent's interception connection drops, the session ends as
  `browser_crashed` instead of continuing unenforced.
- Safe-action mode ([safe-actions.md](safe-actions.md)) runs in the same
  interceptor, after this policy and the resource map: a request the policy
  refuses is never held.
