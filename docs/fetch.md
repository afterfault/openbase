# Fetch API

`POST /v1/fetch` retrieves one URL and returns its status, headers, final URL
and content. It is Browserbase's Fetch API with two engines.

[![Fetch and Search API calls with curl](media/demos/fetch-search.png)](media/demos/fetch-search.mp4)

```bash
curl -s http://127.0.0.1:8080/v1/fetch -H "X-BB-API-Key: $KEY" \
  -H 'content-type: application/json' \
  -d '{"url":"https://example.com","format":"markdown"}'
```

```ts
const res = await bb.fetchAPI.create({ url: "https://example.com", format: "markdown" });
```

## Request

| Field | Default | Notes |
| --- | --- | --- |
| `url` | required | `http` or `https`, at most 2048 characters. |
| `format` | `raw` | `raw` (the body as served), `markdown` or `text`. `json` and `schema` (model extraction) answer `501`: OpenBase makes no model calls. |
| `allowRedirects` | `false` | Follow up to 10 redirects. Without it a redirect is returned as is. |
| `allowInsecureSsl` | `false` | Accept invalid certificates. |
| `proxies` | none | Same shape as session `proxies`. |
| `engine` | `browser` | *OpenBase extension.* `browser` loads the page in a short-lived session, so scripts run; `http` is a plain HTTP client, much faster, for pages that need no JavaScript (see [Engines](#engines)). |
| `timeout` | `60` | *OpenBase extension.* Seconds, 1 to 120. |
| `screenshot` | `false` | *OpenBase extension, browser engine only.* Adds a full-viewport PNG as base64. |
| `contextId` | none | *OpenBase extension, browser engine only.* Load the page with a saved context (read-only). |

Unknown fields answer `400`.

## Response

```json
{ "id": "…", "statusCode": 200, "headers": {"content-type": "text/html"}, "content": "This domain is for use…",
  "contentType": "text/html", "encoding": "utf-8" }
```

`statusCode` is the target's status: a 404 page is a successful fetch. The body keeps
the Browserbase shape exactly. *OpenBase extensions* travel as response headers:
`X-OpenBase-Final-Url` is the final URL after redirects and `X-OpenBase-Engine` is
`browser` or `http`. `screenshot` (base64 PNG) appears only when the request asks for it. Binary bodies in `raw` come back base64 with `encoding: "base64"`.

## Engines

The **browser** engine waits for the page's load event. When the page is
still empty then, it gives the page's scripts up to 4 seconds to render it.
When the page is a bot check that runs in the browser ("Just a moment...",
"Performing security verification"), it waits up to 20 seconds, within
`timeout`, for the check to finish and the site's page to load, as it would
for a person. It never solves or works around a check: a page still checking
when the wait ends is returned as it is, with its status.

The **http** engine sends an honest User-Agent (`OpenBase-Fetch/1`) with the
browser engine's `Accept-Language` (`en-US`). When a site refuses it (`401`,
`403`, `429`, `503` or a dropped connection), or the page is HTML with almost
no text and scripts that would render it, the fetch is tried once more with the browser
engine, when the server has one; `X-OpenBase-Engine` says which engine
answered. If the browser fails too, the http engine's answer stands.

## Limits and errors

| Case | Answer |
| --- | --- |
| Content larger than `OPENBASE_FETCH_MAX_BYTES` (default 5 MiB): the body for `raw` and non-HTML pages, the converted output for `markdown` and `text` (whose page may be up to four times the limit) | `502` |
| Redirect loop or more than 10 redirects | `502` |
| Target unreachable, TLS failure | `502` |
| Past `timeout` | `504` |
| Target resolves to loopback, private, link-local (cloud metadata), CGNAT or other non-public ranges | `400` |

The address policy is the one sessions use: names are
resolved by OpenBase and only checked addresses are dialled, every redirect hop
is checked again, and `OPENBASE_EGRESS_ALLOW` opens specific ranges. The browser
engine goes through the session's egress proxy, so the page's subresources are
held to the same policy. Requests sent through an `OPENBASE_PROXY_POOL` proxy are
checked the same way at every hop, but the proxy itself resolves and dials the
target, so pool proxies must enforce their own deny list (loopback, private,
link-local and metadata ranges); OpenBase cannot see where a proxy connects.

With `allowRedirects` false (the default) both engines answer with the redirect
itself: its status code and its `location` header, without following it.
