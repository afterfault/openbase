# Deterministic runs

A resource map pins the web a session sees. OpenBase stores responses once, then answers a session's matching requests from them, inside Chromium, before they reach the network. Pages keep their original URLs, cookies and origins, so scripts, redirects and `fetch` calls behave as they did when the responses were stored. Use it to make agent evals and regression tests repeatable, to keep running when a site is down or has changed, and to test against a fixed copy of a page.

## Quick start

1. Create a session in record mode. It browses the live web and stores every response it gets:

   ```json
   POST /v1/sessions
   {"browserSettings": {"resourceMap": {"mode": "record"}}}
   ```

2. After it ends, turn what it stored into a map:

   ```json
   POST /v1/x/resource-maps
   {"sessionId": "<session id>", "name": "checkout flow, 2026-11-26"}
   ```

   The answer is `{id, createdAt, name, source, entries, bytes, skipped}`. `skipped` counts responses that could not be stored (see [Limits](#limits)). Cookies and `Authorization` headers are left out unless the session asked to keep them (see [Credentials](#credentials)).

3. Run later sessions from the map:

   ```json
   POST /v1/sessions
   {"browserSettings": {"resourceMap": {"id": "<map id>", "mode": "strict"}}}
   ```

The integration test `TestObserve` (`cmd/openbase/observe_integration_test.go`) does exactly this against a local site whose answers change on every request: it records a page that follows a redirect, loads a script and POSTs to an API, stops the site, and checks that a strict session renders the same DOM and text.

From the CLI:

```sh
openbase resource-maps create --session SESSION_ID --name "checkout flow"
openbase resource-maps create --har capture.har
openbase resource-maps create --dir ./site        # a directory with manifest.json
openbase resource-maps list
openbase resource-maps delete MAP_ID
openbase term --resource-map MAP_ID --resource-map-mode strict
```

The MCP `session_create` tool takes `resourceMapId`, `resourceMapMode`, `wireTiming` and `statsTimeline`. SDKs pass `browserSettings` through unchanged, so the JSON above works from any Browserbase SDK.

## Modes

| `browserSettings.resourceMap` | What happens |
| --- | --- |
| `{"mode": "record"}` | Requests go to the network as usual. Each response's status, headers and body are stored with the session, without credentials. Takes no `id`. `"keepCredentials": true` keeps cookies and `Authorization` headers. |
| `{"id": "...", "mode": "strict"}` | Matching requests are answered from the map. Any other request fails with `net::ERR_INTERNET_DISCONNECTED` and is listed in the session's map report. Nothing reaches the network: the session's egress proxy refuses every connection, so preconnects, `dns-prefetch`, WebSockets and developer tunnels fail too, and each refused connection is listed in the report as `socket`. |
| `{"id": "...", "mode": "passthrough"}` | Matching requests are answered from the map. Other requests go to the network, through the same egress proxy and navigation policy as any session, and are listed in the report. |

The map is downloaded and indexed before the browser takes its first client, so no request runs unanswered by it. A session whose map cannot be loaded (deleted, or too large) fails to start.

`GET /v1/x/sessions/{id}/resource-map` reports what a session did with its map: `{mode, resourceMapId, served, passedThrough, failed, blocked, unmapped: [...], dropped}` for strict and passthrough sessions (`unmapped` lists up to 5,000 requests the map did not hold or was not allowed to answer, with method, URL, resource type and what happened: `miss`, `passthrough`, `blocked` or `socket`), `{mode, captured, dropped}` for record mode. URLs have credentials removed and secret query parameters (`token`, `key`, `password` and the like) masked.

## Maps never widen egress

A map can only take traffic away from the network, never add any:

- Answers are made inside the browser and never open a connection, so a map cannot reach a host the session could not.
- The navigation policy is checked before the map, its domain rules (`blockedDomains`, `allowedDomains`) as well as its URL rules. A request the policy blocks is blocked even when the map holds a response for it.
- The egress proxy's own rules are applied to every answer too: a host outside the session's `allowedDomains`, a private address given as an IP literal (`10.0.0.1`, `[::1]`) or `localhost` is refused with `ERR_BLOCKED_BY_CLIENT` and reported as a navigation violation, unless `OPENBASE_EGRESS_ALLOW` or a developer tunnel allows it. Host names are not resolved for this check: an answer opens no connection, so what a name resolves to cannot be reached through it, and resolving would itself send a DNS query from a strict session.
- In passthrough mode, unmatched requests take the ordinary path through the session's egress proxy, `allowedDomains`, private-network rules and navigation policy.
- Maps belong to one project. A session can only use its own project's maps; another project's id is `400`, as if it did not exist.

## Credentials

Record mode stores what a site sent, and a session that logs in receives secrets. By default:

- `Set-Cookie`, `Authorization`, `Cookie`, `Proxy-Authorization` and headers named like a token or API key are dropped from stored responses. A map from a HAR upload drops them the same way.
- Request bodies are matched by `bodyHmac`, an HMAC-SHA256 keyed per project from `OPENBASE_SECRET_KEY`, never by a plain hash, so a stored map cannot be used to guess a password offline. Rotating `OPENBASE_SECRET_KEY` changes the key: entries recorded before then no longer match request bodies (entries without a body digest still match).
- Maps made from sessions follow `OPENBASE_RETENTION_DAYS`, like the session data they came from. Uploaded maps stay until deleted.

**Keeping credentials.** `browserSettings.resourceMap.keepCredentials: true` (record mode), or `?keepCredentials=true` on `POST /v1/x/resource-maps` for a HAR upload, keeps those headers (a map made from a session keeps them when either is set). Use it only for test accounts: anyone with the project's API key can download the map's archive, and a strict session plants the stored cookies into its browser. Response bodies are stored as sent either way, so a token returned in a JSON body is kept.

## Sources

`POST /v1/x/resource-maps` accepts four kinds of body. A `name` (at most 200 characters) can be given in the body or as `?name=`.

| Body | Content-Type | Notes |
| --- | --- | --- |
| `{"sessionId": "..."}` | `application/json` | The responses a record-mode session stored. |
| `{"har": {...}}` or a bare HAR (`{"log": {...}}`) | `application/json` | HAR 1.2 with response bodies, e.g. from Chrome DevTools or Playwright (`recordHar`). Entries without a response (status 0), `304` and `206` answers and `data:` URLs are skipped and counted. OpenBase's own `GET /v1/x/sessions/{id}/har` holds timings, not bodies; use a record-mode session instead. |
| `{"entries": [...]}` | `application/json` | A manifest with inline bodies (`bodyText` or `bodyBase64`). |
| A tar or tar.gz of a directory | `application/x-tar`, `application/gzip` or `application/octet-stream` | A top-level `manifest.json` plus the files its entries name in `bodyFile`. |

A manifest entry:

```json
{
  "method": "POST",
  "url": "https://shop.example/api/cart",
  "bodySha256": "6b86b273ff34fce19d6b804eff5a3f5747ada4eaa22f1d49c01e52ddb7875b4b",
  "status": 200,
  "headers": {"Cache-Control": "no-store"},
  "contentType": "application/json",
  "bodyFile": "bodies/cart.json"
}
```

- `method` defaults to `GET`; `*` matches any method.
- `url` is an absolute `http` or `https` URL without credentials. The fragment is ignored.
- `pattern: true` makes `url` a glob: each `*` matches any run of characters, and a leading `*://` matches both schemes, e.g. `*://cdn.example/assets/*`.
- `bodySha256` (optional) is the hex SHA-256 of the request body. An entry with one answers only that body; entries without one answer any body. Maps built from sessions and HARs carry `bodyHmac` instead (see [Credentials](#credentials)); an entry has at most one of the two.
- `status` defaults to `200`. A redirect (`3xx`) needs a `Location` header; the browser follows it and asks the map again for the next URL.
- `headers` are sent as given, except `Content-Encoding`, `Content-Length` and `Transfer-Encoding`, which are dropped because bodies are stored decoded. `contentType` is a shortcut for `Content-Type`; without either, a `bodyFile` gets one from its extension.
- Give at most one of `bodyFile`, `bodyText` and `bodyBase64`; none means an empty body.

Directory archives may hold only regular files and directories. Absolute names, `..`, backslashes, control characters, links and devices are refused, as is a `bodyFile` that leaves the directory. `openbase resource-maps create --dir` packs a directory with the same rules, skipping links.

## Matching

1. The request's method and URL (without fragment) are looked up among exact entries, first for its method, then for `*`. URLs are compared the way Chromium reports them: scheme and host in lower case, IDN hosts in punycode, the default port dropped and an empty path as `/`, so `HTTPS://Shop.Example:443` in a manifest matches `https://shop.example/`.
2. Among those, entries whose `bodySha256` or `bodyHmac` equals the request body's digest win; otherwise entries without a digest are used.
3. When several entries share a method, URL and digest, they are served in the order they were stored, and the last one repeats. A page that polls an endpoint sees the stored sequence, then its final state.
4. If no exact entry matches, the first pattern entry that matches is used.

## Limits

| Limit | Value |
| --- | --- |
| Bodies in one map | `OPENBASE_RESOURCE_MAP_MAX_BYTES` (default `64m`, `1m` to `1g`) |
| One body | 16 MiB |
| Entries | 20,000 |
| Headers per entry | 200 |
| URL | 8 KiB |
| Maps per project | `OPENBASE_RESOURCE_MAP_PROJECT_MAX_COUNT` (default `100`); one more is `429` |
| Bytes per project | `OPENBASE_RESOURCE_MAP_PROJECT_MAX_BYTES` (default `2g`); over it is `413` |
| Uploads at once | 3 per control plane, 1 per project (`429` while one runs) |
| tar.gz upload expansion | at most 100 times the compressed size |

A record-mode session stores responses until the map limit is reached. A body refused for the limit costs nothing, so later smaller bodies are still stored. Responses it does not store are counted as `skipped` when the map is made: bodies over the limits, requests that failed, `304` and `206` answers, and responses that stream: event streams (`text/event-stream`), media, `multipart/x-mixed-replace`, downloads (`Content-Disposition: attachment`). Those streams reach the page as they arrive and are never held.

Bodies are read from Chromium in 1 MiB chunks, up to 16 MiB and 60 seconds each. A body whose `Content-Length` is over the cap goes to the page unrecorded. A body without a length that turns out to be over the cap, or still arriving after 60 seconds, cannot be handed back whole, so that one request fails in the page (`net::ERR_FAILED`); the session goes on.

Stored response lines count against `OPENBASE_OBSERVE_MAX_BYTES` with the session's recording and logs, base64 encoded (4/3 of their size). The control plane refuses to start when `OPENBASE_OBSERVE_MAX_BYTES` is under 4/3 of `OPENBASE_RESOURCE_MAP_MAX_BYTES` plus 16m, so the map limit, not the observe cap, ends a recording.

## What a map does not cover

- **WebSockets, WebTransport and WebRTC.** Chromium's request interception does not see them. In strict mode the egress proxy refuses their connections (WebRTC over UDP never had a path out); in passthrough and record mode they go to the egress proxy like any session's traffic.
- **Requests that are not HTTP(S)**: `data:`, `blob:` and `about:` URLs need no map.
- **Page code that is not deterministic.** A map pins responses, not the clock, `Math.random` or animation timing. Pages that render the time or random ids will differ.
- **Browser state outside the network**: cookies, storage and service-worker caches from a context are used as they are.

## Deleting a map

`DELETE /v1/x/resource-maps/{id}` removes the map and its stored archive. Running sessions that already loaded it keep answering from their copy. Sessions created with it that have not started yet fail to start.

## API

| Endpoint | Purpose |
| --- | --- |
| `POST /v1/x/resource-maps` | Create a map (see [Sources](#sources)). `201`; `400` for an invalid source, `413` over the size or project byte limit, `429` at the project's map count or while another upload of the project runs. |
| `GET /v1/x/resource-maps` | The project's maps, newest first (`limit` 1-1000). |
| `GET /v1/x/resource-maps/{id}` | One map's metadata. |
| `GET /v1/x/resource-maps/{id}/archive` | The stored map as tar.gz: a normalized `manifest.json` (version 1) plus `bodies/`, for inspection or backup. |
| `DELETE /v1/x/resource-maps/{id}` | Delete it. |
| `GET /v1/x/sessions/{id}/resource-map` | The session's map report. |
