# Privacy settings

A browser session often sees personal data: a signed-in account page shows a
name, an address, an email, a phone number or the last digits of a card. The
privacy setting decides what OpenBase keeps of it after the page is gone. It
applies to everything OpenBase stores for a session: recordings, screenshots,
logs and stored responses. It does not change what the browser itself shows
the agent that drives it.

## Levels

| Level | Recordings and screenshots | Logs | Stored responses |
| --- | --- | --- | --- |
| `standard` (default) | Stored with every form field painted over, and form values masked in the DOM recording | Credentials and typed text removed | Never for a session on a saved context |
| `strict` | Not stored at all | Credentials and typed text removed | Never |

### Standard

- **DOM recording.** The rrweb recording masks the value of every input,
  select and text area (`maskAllInputs`), and the text of editable regions
  (`contenteditable`). A recording shows that a field was there and that
  someone typed into it, never what was typed.
- **Screencast frames and stored screenshots.** Every text input, text area,
  select, editable region and embedded frame is painted over with a flat grey
  box before the image is stored. That covers password, payment, address,
  email and phone fields whatever the site calls them. Field positions are
  measured in an isolated world that page scripts cannot see or change, both
  before and after the image is taken, and both positions are covered, so a
  field that moves while the frame is captured is still covered.
  Fields inside closed shadow roots, which page scripts and the isolated
  world cannot reach, are found from a DOM snapshot taken through the
  browser's debugging protocol. That snapshot runs before every stored
  screenshot, and while frames are stored it runs again at most every half
  second, or less often on large pages (at most ten times what one snapshot
  costs, and at least every ten seconds). A frame stored between two
  snapshots is covered from the snapshot before and after it; one with no
  snapshot near it is painted over whole.
  A frame that cannot be masked is not stored: one taken before the page
  reported its fields, one that waited more than two seconds for a report, or
  one of a pinch-zoomed page that shows a field.
- **Screenshots an agent asks for.** The image returned to the agent over CDP
  or MCP is the page as it is: the agent already sees the page. The copy
  OpenBase stores as an artifact (`screenshot`, `diff` and the frames of
  `record_flow`) is masked, and so is the screenshot a safe-action hold keeps
  of the held page. A `record_flow` frame whose fields cannot be measured is
  stored as a grey image; a held page's screenshot that cannot be masked is
  not kept.
- **Logs.** The CDP log keeps the parameters of a fixed list of known
  commands (navigation, input events, tab and target control, emulation and
  the like), and the results only of commands that return protocol ids,
  numbers and status. Any other command, including ones a future Chromium
  adds, is logged as its method, its size and the ids it names. Even for
  listed commands the log never holds `Cookie`, `Set-Cookie`,
  `Authorization` or `Proxy-Authorization` values, cookie values in any
  command or result, text sent with `Input.insertText` or key events, request
  and response bodies, values passed into the page with
  `Runtime.callFunctionOn`, or page content (screenshots, PDFs, page HTML
  and snapshots, DOM and accessibility trees, and what `Runtime.evaluate`
  and `Runtime.callFunctionOn` read from the page). URLs lose their user
  info, query and fragment, and error details are dropped. It keeps the
  method, the target, the timing and the script a client ran. The network
  log keeps URL, method, status, type, size and timing, never headers or
  bodies.
- **Performance traces.** The HAR that MCP `perf_trace` saves keeps each
  request's method, URL (query values with secret-looking names masked),
  status, sizes, timings and the values of headers that describe the
  transfer (type, length, caching, encoding, CORS and fetch metadata). Other
  headers, cookies among them, keep their name only, and request bodies are
  never kept, only their size and type.
- **MCP steps.** Every MCP tool call is stored as a step of its run. A step
  never keeps the value typed or chosen with `type`, `fill` or
  `select_option` (only its length), and field values in stored page text
  (`value="..."` attributes, and the values a snapshot shows next to a
  field) are replaced by their length.
- **Stored responses.** The resource map's `record` mode stores response
  bodies. It is refused on a session that starts from a saved context, whose
  pages are signed in.

### Strict

Everything in standard, and:

- No DOM recording and no screencast frames: `recordSession` is turned off
  for the session, so there is nothing to render into a video later.
- No stored screenshots: MCP `screenshot`, `diff` and `record_flow` return
  an error instead of saving an artifact, and safe-action holds record no
  screenshot of the held page.
- No resource-map `record` mode.
- `perf_trace` keeps only timings: each request's method, URL without its
  query, status, sizes and timings, and no headers.

Console and network logs are still kept, as in standard.

## Setting it

A project has one setting, and a session can raise it but never lower it:
the session runs at the stricter of the two.

```sh
# The project's setting
curl -X PUT http://127.0.0.1:8080/v1/x/privacy -H "X-BB-API-Key: $KEY" \
  -H 'Content-Type: application/json' -d '{"privacy":"strict"}'
curl http://127.0.0.1:8080/v1/x/privacy -H "X-BB-API-Key: $KEY"
# {"privacy":"strict"}

# One session
curl -X POST http://127.0.0.1:8080/v1/sessions -H "X-BB-API-Key: $KEY" \
  -H 'Content-Type: application/json' \
  -d '{"browserSettings":{"privacy":"strict"}}'
```

| Request | Result |
| --- | --- |
| `PUT /v1/x/privacy` with `standard` or `strict` | `200` and the new setting. Sessions created afterwards use it. Running sessions keep their recording setting, but MCP tools read the project's setting on every call, so they stop storing screenshots at once. |
| `PUT /v1/x/privacy` with anything else | `400` |
| `browserSettings.privacy` other than `standard` or `strict` | `400` |
| `browserSettings.privacy: "standard"` in a strict project | The session runs strict. |
| `recordSession: true` under strict | The session runs without a recording. |
| `browserSettings.resourceMap.mode: "record"` under strict, or with `browserSettings.context` | `400` |

## What the setting does not cover

- What the agent sees and does: the browser shows it the page unmasked, and
  what it does with that is up to its own code.
- Data the project chooses to keep: saved contexts hold the cookies and
  storage of a signed-in profile, because that is their job. They are
  encrypted at rest under the project's key
  ([encryption at rest](encryption-at-rest.md)).
- Text a page shows outside form fields, such as a name in a heading or an
  address in a table. Standard covers form fields; for pages like these,
  use strict.

## Recording for compiled functions

A run is recorded for [compiling](compile.md#what-is-recorded) only when the
agent asks for it with `run_start compile=true`. Without it, a standard
session's run stores, of each call the page made, only its method, its
address without the query, its status and the types of its body fields:
never a query, header or body value. With it, the run stores each call as a
template: values typed become placeholders and answers keep only their
shape, but other values the page put in the call are stored. Under `strict`
nothing is recorded for compiling, with or without `compile=true`.

## Links and sessions shared within a project

- **Leaked links.** `POST /v1/x/sessions/{id}/links/revoke` ends every
  live-view, recording and handoff link of one session.
  `POST /v1/x/links/revoke` (project API key) does the same for every session
  of the project at once, for when links leaked somewhere you cannot list:
  open views close, open handoffs end, and links issued afterwards work.
- **Agents sharing a key.** Over MCP, each session records who started it:
  the API key and the MCP client. `sessions_list` shows the caller's own
  sessions unless it passes `all=true`, and `session_use` or
  `tunnel_attach` on a session another client started is refused, naming
  that client, unless it passes `force=true`. This keeps agents from
  driving each other's browsers by mistake; it does not separate people who
  hold the same key, since any of them can pass `force=true`. Give each
  team or tenant its own project for that. See [MCP](mcp.md#session-owners).

How the other boundaries hold (who can reach a session, what an operator can
see) is in the [security model](security-model.md).
