# Search API

`POST /v1/search` runs a web search and returns normalised results. OpenBase
needs no paid keys: it queries a [SearXNG](https://docs.searxng.org) instance
the operator runs, set with `OPENBASE_SEARCH_URL`. Without one the endpoint
answers `501`.

[![Fetch and Search API calls with curl](media/demos/fetch-search.png)](media/demos/fetch-search.mp4)

## Running SearXNG

The compose file has an opt-in `search` profile, pinned by image digest, with
settings in `deploy/compose/searxng/settings.yml` (JSON output on, rate limiter off,
a few general engines):

```bash
OPENBASE_SEARCH_URL=http://searxng:8080 docker compose --profile search up -d
```

Any SearXNG with `json` in `search.formats` works; point `OPENBASE_SEARCH_URL` at it.
SearXNG is only reachable from the control plane, never published.

## Request

| Field | Default | Notes |
| --- | --- | --- |
| `query` | required | 1 to 200 characters. |
| `numResults` | `10` | 1 to 25. |
| `includeDomains`, `excludeDomains` | none | 1 to 1200 host names each; a name matches itself and its subdomains. Results are filtered after the backend answers, reading up to three backend pages to fill `numResults`. |
| `startPublishedDate`, `endPublishedDate` | none | RFC 3339. A date filter drops results whose published date the backend does not know. |
| `maxAgeHours` | none | 1 to 720; the later of it and `startPublishedDate` wins. |
| `excerpts` | | Accepted; each result carries its snippet as its one excerpt. |

`category`, `userLocation`, `moderation`, `objective`, `provider` and `mode`
answer `400`: SearXNG has no equivalent, and `provider` would select a paid
backend.

## Response

```json
{ "requestId": "…", "query": "alan turing",
  "results": [ { "id": "1", "url": "https://en.wikipedia.org/wiki/Alan_Turing", "title": "Alan Turing",
                 "snippet": "…", "excerpts": ["…"], "rank": 1, "publishedDate": "2024-01-01T00:00:00Z" } ] }
```

`id` and `rank` count from 1 in the order SearXNG returned, after filtering and de-duplication. A backend error or timeout
(30 s) answers `502`.

## Other backends

The backend is an interface (`internal/search.Backend`) with one method; a
new one only has to return results in this shape.
