# Search API

`POST /v1/search` runs a web search and returns normalised results. The free
default needs no paid keys: OpenBase queries a [SearXNG](https://docs.searxng.org)
instance, set with `OPENBASE_SEARCH_URL`, which the compose file and
`openbase up` run and point at by default. A hosted search
provider (Exa, Parallel, Brave Search, Tavily or Search1API) can answer instead, with the
operator's own key, and SearXNG behind it as the fallback. With neither set the
endpoint answers `501`.

[![Fetch and Search API calls with curl](media/demos/fetch-search.png)](media/demos/fetch-search.mp4)

## Running SearXNG

Search is on by default. The compose file runs a `searxng` service, pinned by
image digest, with settings in `deploy/compose/searxng/settings.yml` (JSON
output on, rate limiter off), and `OPENBASE_SEARCH_URL` defaults to
`http://searxng:8080`. `openbase up` starts the same service and writes those
settings to `searxng/settings.yml` in its stack folder
(`~/.openbase/stacks/NAME/`).

To turn search off, set the variable to an empty value; `/v1/search` then
answers `501` unless a provider is set, and the `searxng` service can be left
out:

```bash
OPENBASE_SEARCH_URL= docker compose up -d --scale searxng=0
```

Any SearXNG with `json` in `search.formats` works; point `OPENBASE_SEARCH_URL` at it.
SearXNG is only reachable from the control plane, never published.

The default engines are Yahoo, Yandex and Wikipedia's full-text search. They
were picked by measurement from a datacenter address: on 20 factual
questions, Yahoo had the answer in its first ten results for 14, and Yandex
added 2 more. Most other engines refuse datacenter addresses outright
(DuckDuckGo and Startpage with a CAPTCHA, Google, Qwant and Mojeek with
access denied, Brave with too many requests), and Bing answers with pages
unrelated to the question (the answer in its first ten results for 1 of 20).
Search engines decide per address, so the same engine can work from one
server and not from another. Edit `settings.yml` to try others; OpenBase
checks whatever is enabled.

## Engine health

OpenBase checks every enabled SearXNG engine at start-up and every
`OPENBASE_SEARCH_PROBE_INTERVAL` (default `30m`) with a few questions whose
answers are known, and asks only the engines that answered. An engine is:

| State | Meaning |
| --- | --- |
| `ok` | Answered the probe questions. |
| `blocked` | CAPTCHA, access denied (403) or too many requests (429). A block seen on a live search also takes the engine out for five minutes. |
| `junk` | Returned results, but not the known answers: pages unrelated to the question. |
| `empty` | No results and no error. Still asked. |
| `error` | Timeouts and other failures. |

`GET /healthz` shows it (it still answers `200` when search is unusable):

```json
{ "status": "ok",
  "search": { "backend": "searxng", "usable": true, "probed": "2026-11-30T09:00:00Z",
    "engines": [ { "name": "yahoo", "state": "ok", "checked": "…" },
                 { "name": "duckduckgo", "state": "blocked", "reason": "CAPTCHA", "checked": "…" } ] } }
```

With a provider set, `search` describes the provider (`usable` is false after
a failed call, with the error as `reason`) and `search.fallback` the SearXNG
engines.

## No usable results

A search never answers with a silent empty or junk list. When every engine is
blocked, fails or comes back empty, or when the results do not mention the
query's words at all, the endpoint answers `503` and says why, engine by
engine:

```json
{ "statusCode": 503, "error": "Service Unavailable",
  "message": "no usable results: engines blocked or empty (duckduckgo: CAPTCHA; yahoo: too many requests (429)). Search engines often block datacenter addresses: set a search provider, or run SearXNG where its engines answer (see docs/search.md)" }
```

A filter (`includeDomains`, dates) that removes every result is not an error:
that answers `200` with an empty list.

### Servers on datacenter addresses

Search engines treat cloud and VPS addresses with suspicion, and which ones
answer changes over time. When `/healthz` shows most engines blocked:

- **Use a provider** (below). Providers serve API traffic from anywhere.
- **Run SearXNG where its engines answer**, on a residential or office
  connection, and point `OPENBASE_SEARCH_URL` at it over a private network
  (WireGuard, Tailscale). A [home exit](home-exit.md) (`OPENBASE_EXIT`)
  carries browser sessions only, not search; the machine that runs one is
  often a good place for SearXNG too.
- **Give SearXNG an outgoing proxy** with `outgoing.proxies` in
  `settings.yml` (see SearXNG's documentation).

## Providers

| `OPENBASE_SEARCH_PROVIDER` | Key (`OPENBASE_SEARCH_API_KEY`, or) | Passed to the provider |
| --- | --- | --- |
| `exa` | `EXA_API_KEY` | count, domains, dates; results carry highlights as excerpts |
| `parallel` | `PARALLEL_API_KEY` | count; results carry excerpts |
| `brave` | `BRAVE_API_KEY` | count (at most 20); description and extra snippets as excerpts |
| `tavily` | `TAVILY_API_KEY` | count (at most 20), domains |
| `search1api` | `SEARCH1API_KEY` | count (at most 50), domains |

```bash
OPENBASE_SEARCH_PROVIDER=exa OPENBASE_SEARCH_API_KEY=... docker compose up -d
```

The compose file passes `OPENBASE_SEARCH_PROVIDER` and
`OPENBASE_SEARCH_API_KEY` through; the vendor variables work when OpenBase
runs outside compose. A provider without a key stops OpenBase at start-up.
Every filter is applied again to what the provider returns. Each search is
one provider call, billed to your account by the provider.

With `OPENBASE_SEARCH_URL` set as well (compose sets it by default), SearXNG answers whenever the provider
fails (an error, a timeout, or no results), and the failure is logged. The
provider is the operator's choice: the request field `provider` still
answers `400`.

## Multi-part questions

A question that joins several facts, such as "How old was the director of
the 1994 film that won the Academy Award for Best Picture when the Berlin
Wall fell?", rarely finds every page it needs as one query: a general web engine matches the whole sentence and
returns pages about none of its parts. OpenBase splits such a question into
short keyword queries, one per part, and searches them together with the
question as sent:

```text
How old was the director of the 1994 film that won the Academy Award for Best Picture when the Berlin Wall fell?
old director 1994 film
won Academy Award for Best Picture
Berlin Wall fell
```

The split uses text rules, with no language model: sentences, commas and
words such as *when*, *that*, *which*, *after* and *than* separate the parts;
names (capitalised words), quoted phrases and years anchor them. A part with
no name, quoted phrase or year joins the part before it, and a part that is
only a name gets the relation the question asks about ("Michael Schumacher
races"). A plan has at most three keyword queries of at most eight words.

The queries run at once, 20 results each. Their results are merged into one
list: one result per page (the same URL with or without `www.`, a trailing
slash or a `#fragment`), its snippets ordered by how much of the question
they mention (up to three, the best as `snippet`), and the pages ranked by
how much of the whole question they mention and how high the queries ranked
them. Domain and date filters apply to every query. A keyword query that
finds nothing is named in `X-OpenBase-Search-Degraded` and skipped; the
search fails only when every query fails.

`OPENBASE_SEARCH_PLAN` sets when this happens:

| Value | Plans |
| --- | --- |
| `auto` (default) | Questions with at least ten content words that split into two or more parts, on the built-in engines. Shorter queries are searched as sent, exactly as before. Hosted providers get the query as sent: they read whole questions, and each query costs a call. |
| `off` | Nothing: every query is searched as sent. |
| `always` | Every query that splits into two or more parts, on any backend, hosted providers included. |

A planned search sends up to four queries to the backend instead of one.

## Request

| Field | Default | Notes |
| --- | --- | --- |
| `query` | required | 1 to 1000 characters, room for a multi-hop question written out in full. |
| `numResults` | `10` | 1 to 25. |
| `includeDomains`, `excludeDomains` | none | 1 to 1200 host names each; a name matches itself and its subdomains. Results are filtered after the backend answers, reading up to three SearXNG pages to fill `numResults`. |
| `startPublishedDate`, `endPublishedDate` | none | RFC 3339. A date filter drops results whose published date the backend does not know. |
| `maxAgeHours` | none | 1 to 720; the later of it and `startPublishedDate` wins. |
| `excerpts` | | Accepted; each result carries the provider's excerpts, or its snippet as its one excerpt. |

`category`, `userLocation`, `moderation`, `objective`, `provider` and `mode`
answer `400`: SearXNG has no equivalent, and the provider is set by the
operator, not per request.

## Response

```json
{ "requestId": "…", "query": "alan turing",
  "results": [ { "id": "1", "url": "https://en.wikipedia.org/wiki/Alan_Turing", "title": "Alan Turing",
                 "snippet": "…", "excerpts": ["…"], "rank": 1, "publishedDate": "2024-01-01T00:00:00Z" } ] }
```

`id` and `rank` count from 1 in the order the backend returned, after
filtering and de-duplication.

When the query was split into parts ([above](#multi-part-questions)), the
body also has `subQueries`, an *OpenBase extension*: every query that was
searched, the query as sent first. `id` and `rank` then follow the merged
ranking. A query searched as sent has no `subQueries`.

```json
{ "requestId": "…", "query": "How old was the director of the 1994 film that won the Academy Award for Best Picture when the Berlin Wall fell?",
  "subQueries": ["How old was the director of the 1994 film that won the Academy Award for Best Picture when the Berlin Wall fell?",
                 "old director 1994 film", "won Academy Award for Best Picture", "Berlin Wall fell"],
  "results": [ … ] }
```

When the search answered but not at full strength, the *OpenBase extension*
header `X-OpenBase-Search-Degraded` says why, so an agent can weigh the
results: each engine that did not respond to this query and its reason
(`duckduckgo: CAPTCHA; bing: timeout`), or that the provider failed and the
built-in engines answered. The body keeps the Browserbase shape.

| Case | Answer |
| --- | --- |
| No usable results (above) | `503`, with each engine's reason |
| Backend error or timeout (30 s) | `502`, with the backend's error |
| No backend configured | `501` |

## Other backends

The backend is an interface (`internal/search.Backend`) with one method; a
new one only has to return results in this shape.
