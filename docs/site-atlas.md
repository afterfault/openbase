# Site atlas

Every run an agent makes on a site teaches OpenBase how that site works, so the
next run there is faster and cheaper. The site atlas keeps, per project and
per origin (`scheme://host[:port]`):

- **Affordances**: the search box, login form, pagination and filters, each
  with a durable CSS locator to act on directly and how it was confirmed:
  `observed` (found in the page) or `used` (an agent's action went through
  it: typing into it, or a page load of its form's action).
- **Endpoints**: requests the site's pages make to their own origin that
  succeeded: XHR and fetch calls answering JSON, and page loads with a query
  string. Each has its method, path template (ids, tokens and personal data
  become `{id}`), query parameter names, auth kind (`none`, `bearer`,
  `basic`, `authorization` or `api-key-header`, read from header names and
  the scheme word only), status, media type, a hash of the JSON response's
  shape (keys and value types, never values) and how often it was seen.
- **Limits**: HTTP 429, 403 and bot checks the site answered with, the largest
  `Retry-After` it sent, the gap since the previous page load that led to
  the block, and the pace to keep between page loads.
- **Skills**: compiled micro-skills (login, search, export) registered for the
  origin over the API.

## What agents see

The first time an MCP connection's `navigate` reaches an origin the atlas
knows, the result ends with a short note (at most five lines):

    site atlas for https://shop.example.com (learned by this project's agents; site_atlas lists all):
    - search: type into input[name="q"] (form GET /search); used before
    - login: user input[name="email"], password input[name="password"], submit button[type="submit"]
    - endpoints: GET /api/search?q (json), GET /search?q (html) +1 more
    - pacing: HTTP 429 seen 2x; keep 2s between page loads

The `site_atlas` tool (read only) lists every entry for an origin (`url` or
`origin`; default the current page), optionally of one `kind`, with its
provenance, confidence, how often it was seen, when it was last verified and
when it expires.

## Trust and expiry

- Page content is untrusted. The atlas keeps structure only: locators are
  built from the `id`, `name`, `type`, `role`, `autocomplete` and
  `rel=next` attributes, and only when the value is a short identifier. No
  page text, label, title, typed value, query value, header value or cookie
  is stored, and any value that looks like a secret or personal data (an
  email address, a long digit run, a long hex or token-like string, a JWT, a
  known key prefix) is dropped or templated.
- Confidence starts at 0.5 for an observed affordance, 0.6 for an observed
  endpoint or limit, 0.8 for something used and 0.9 for a registered skill, and rises towards 0.95 each time it is seen
  again. An affordance missing from a full load of the page it was learned on
  loses half its confidence and is deleted below 0.2.
- Entries expire unless seen again: affordances after 30 days, endpoints
  after 14, limits after 7, skills after 60. All expire with
  `OPENBASE_RETENTION_DAYS` and are deleted with their project.
- Sessions with strict privacy and stealth sessions teach the atlas nothing.
  Local mode (`openbase mcp` on this machine's browser) has no atlas.

## Sharing

The atlas is per project. Sharing across projects is opt-in and set by the
server admin: projects put in the same share group read each other's entries
(marked `shared`, without the session id); their own entries come first.

| Request | Body | Response |
| --- | --- | --- |
| `GET /v1/x/admin/projects/{id}/site-atlas` | | `{"projectId", "shareGroup"}` |
| `PUT /v1/x/admin/projects/{id}/site-atlas` | `{"shareGroup": "team-a"}` (lower-case letters, digits, `_`, `-`; `""` stops sharing) | the same |

## API

With a project API key (`X-BB-API-Key`):

| Request | Response |
| --- | --- |
| `GET /v1/x/site-atlas?origin=https://shop.example.com` (or `url=`; optional `kind`) | `{"origin", "entries": [{origin, kind, key, data, source, sessionId, confidence, hits, misses, firstSeen, verifiedAt, expiresAt, shared}]}` |
| `GET /v1/x/site-atlas/origins` | `{"origins": [{origin, entries: {kind: count}, verifiedAt}]}` |
| `DELETE /v1/x/site-atlas?origin=...` (optional `kind`, and `key` with `kind`) | `{"deleted": n}` |
| `GET /v1/x/site-atlas/sharing` | `{"shareGroup"}` |
| `PUT /v1/x/site-atlas/skills` | the skill's entry; `400` for a bad registration, `409` when a newer version is registered |
| `POST /v1/x/site-atlas/skills/verify` `{"origin", "name", "ok"}` | the entry, or `{"deleted": true}` when a failure dropped it below 0.2 |
| `DELETE /v1/x/site-atlas/skills?origin=...&name=...` | `{"deleted": 1}`, or `404` |

A skill registration:

```json
{"origin": "https://shop.example.com", "name": "login", "ref": "compiled:login.3", "version": 3,
 "params": ["email", "password"], "hash": "<sha256 of the program, lower-case hex>",
 "program": {"steps": [{"action": "fill", "selector": "input[name=email]", "value": "{{email}}"}]},
 "sessionId": "optional: the session it was compiled from"}
```

`name` is `^[a-z][a-z0-9_-]{0,39}$`; `program` is optional JSON of at most 32 KiB
and must be structure: a string that looks like a secret or personal data, or
a literal in a field named like a password, token, cookie, email or similar
(other than a selector), is refused. Typed values belong in `{{params}}`.
