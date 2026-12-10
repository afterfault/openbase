<!--
SPDX-FileCopyrightText: 2026 Afterfault
SPDX-License-Identifier: AGPL-3.0-only
-->

# Live fork

`POST /v1/sessions/{id}/fork` starts new sessions that begin where a running
session is, while the source keeps running: its cookies, its open tabs and, in
each tab's top frame, its `localStorage`, `sessionStorage`, IndexedDB and
scroll position, and on request its typed form fields. Live fork is
experimental.

This page describes the Docker runtime. On Firecracker a live fork is a copy of
the whole running machine instead ([Checkpoint and
fork](runtimes/firecracker.md#checkpoint-and-fork)): `stream` works there too,
while `waitSec` and `carry` have no effect and forks have no `carried` object.

## Request

```sh
curl -X POST "$OPENBASE_URL/v1/sessions/$SESSION_ID/fork" \
  -H "X-BB-API-Key: $OPENBASE_API_KEY" -H "Content-Type: application/json" \
  -d '{"count": 5, "waitSec": 30, "carry": ["indexeddb", "scroll"]}'
```

| Field | Default | Meaning |
| --- | --- | --- |
| `count` | `1` | Forks to start, 1 to 50. |
| `waitSec` | `30` | How long forks refused only because too many sessions are starting may wait, for a start slot or for the memory guard, 0 to 300 seconds. `0` does not wait. |
| `carry` | `["indexeddb", "scroll"]` | Page state to carry on top of cookies, tabs and DOM storage: any of `"indexeddb"`, `"forms"`, `"scroll"`. Form fields are carried only when asked for ([Form fields](#form-fields)). An empty list carries none of it. |
| `stream` | `false` | Answer one line per fork as soon as it is ready ([Streamed answer](#streamed-answer)). `Accept: application/x-ndjson` asks for the same. |

An unknown `carry` item or a `waitSec` out of range is answered `400`, as is a
`count` out of range. An unknown source answers `404`, a source that is not
running `409`, and a source asleep under `idleTimeoutSec` `409`.

Forks take the source's viewport, lifetime, region, proxies and egress
settings, resource blocking, CA certificates and extension. Fingerprint
settings (`userAgent`, locale, time zone) and `logSession` are not stored per
session, so forks use the defaults. Forks never record and never persist a
context.

## Waiting for a start slot

Each fork is a session create, admitted like any other, one at a time: a
call's next fork is admitted once the one before it was admitted or refused
for good, and admitted forks start at the same time. A fork the warm pool
serves starts no browser, so it neither takes nor waits for a start slot; it
is admitted past the start cap only while its pool has a ready browser to
spare, and if that browser goes to another session first, it waits for a
start slot as long as the call does. A
fork that needs a cold start and is refused only because
`OPENBASE_MAX_STARTING` sessions are already starting waits, and is tried
again as soon as a start on the same server ends (or about every second,
for starts on other servers), until `waitSec` has passed; after that it
fails with the usual capacity error, and the forks after it are each tried
once. A fork of 20 under a start cap of 3 therefore answers with 20 forks in
one call, in about the time 20 starts take three at a time.

A fork the memory guard refuses (`capacity: the session host is low on
memory`, see [Admission](configuration.md#admission)) waits the same way. The
guard counts every start that is still pending at a whole working set, the
call's own forks among them, so on a small host it holds back part of a large
fork until the forks before it are running. If the host really is low on
memory, the fork fails when `waitSec` has passed.

A fork refused for any other reason fails at once, as before: the deployment's
live sessions (`OPENBASE_MAX_SESSIONS`), the project's concurrency, or a start
that failed.

At most 4 calls of a project and 64 calls on one server wait for start slots
at once. A call beyond either does not wait: its forks that find no slot fail
at once with the usual capacity error and `Retry-After`, as with `waitSec: 0`.

While a create that is not a fork has been refused for start capacity on the
same server in the last `2 × OPENBASE_CAPACITY_RETRY_AFTER` (at least 10 s),
waiting forks on that server leave one start slot free for it to take when
it tries again.

A call reads the source's state once, and its forks share it. A fork admitted
more than 10 s after that gets a fresh copy, read again from the source and
shared by the forks after it, so a fork that waited does not start with
cookies the source has since replaced. If the source is gone by then, or its
state cannot be read, the forks not yet admitted fail with that error; those
already started keep running.

If the client goes away, forks still waiting are not started. Forks already
starting finish with their state in place and keep running until they are
released or reach their timeout, as any session does.

The call can take up to `waitSec` plus a start. A proxy in front of the server
needs a timeout that allows for it, or the client can ask for the streamed
answer.

## Answer

```json
{
  "sourceId": "…",
  "sessions": [{"id": "…", "status": "RUNNING", "connectUrl": "…", "carried": {"…": "…"}}],
  "failed": 0
}
```

`201` with the forks that started, each the usual session object with a
`carried` object, `failed` the number that did not start and `error` the first
reason when some failed. When none started, the answer is that reason's error.

### Streamed answer

With `"stream": true` (or `Accept: application/x-ndjson`) the answer is `201`
with `Content-Type: application/x-ndjson`, written as the forks start: one line
per fork the moment it is running with its state applied (the same session
object as in `sessions` above), then a last line with the summary:

```json
{"id":"…","status":"RUNNING","connectUrl":"…","carried":{"…":"…"}}
{"id":"…","status":"RUNNING","connectUrl":"…","carried":{"…":"…"}}
{"sourceId":"…","failed":0}
```

Forks from the warm pool are on their lines while cold ones still start. A fork
that fails has no line; it is counted in the summary's `failed`, and the
summary's `error` gives the first reason. The status line is sent with the
first fork, so a fork where none starts is answered with that error as usual.
On Firecracker all lines come together, once the forks of the checkpoint
started. A client that stops reading gets no more lines; the forks go on.

### What was carried

```json
"carried": {
  "cookies": 12, "tabs": 2, "localStorage": 8, "sessionStorage": 1,
  "indexeddb": {"databases": 1, "records": 205},
  "forms": {"fields": 3},
  "scroll": {"tabs": 1},
  "skipped": [{"item": "indexeddb", "tab": 0, "what": "app/cache", "reason": "limit", "count": 4000}]
}
```

`indexeddb`, `forms` and `scroll` are present when the request carried them.
`skipped` lists what was left out, at most 64 entries: `item` (`indexeddb`,
`forms`, `scroll`, or `page` for a whole tab), `tab` (its index), `what` (the
database and object store, or the field's name, as the page named them, at
most 200 bytes without control characters) and `count`. The reasons:

| Reason | Meaning |
| --- | --- |
| `limit` | Over a limit below; the rest of that store, form or budget is left out. |
| `too_large` | One record or field is over its size limit. |
| `unsupported` | An IndexedDB value of a type the fork cannot rebuild exactly (see below). |
| `origin_changed` | The source's tab was on another origin when its state was read, or the fork's tab ended on another origin. |
| `page_changed` | The same, for another page of the origin: fields and scroll are left out, IndexedDB is kept. |
| `missing` | A field was not on the fork's page within a second of its load, or the page was too short to scroll to the position. |
| `exists` | The fork already had a database of that name. |
| `timeout` | The tab did not answer or load in time. |
| `failed` | The browser refused to read or write it. |
| `sensitive` | Fields that may hold a secret ([Form fields](#form-fields)); counted, never named. |

## What a fork carries

| State | How | Limit |
| --- | --- | --- |
| Cookies | the whole cookie jar | |
| Tabs | each page's URL, loaded again in the fork | 32 tabs |
| `localStorage`, `sessionStorage` | each tab's top-frame origin | 10,000 items a tab |
| IndexedDB (`indexeddb`) | each tab's top-frame origin: every database with its version, object stores (key path, auto increment), indexes and records | 50 databases a tab, 5,000 records an object store, 1 MiB a record, 8 MiB in all |
| Form fields (`forms`, on request) | each tab's top frame: inputs, text areas, selects, checked state | 500 fields a tab, 64 KiB a field, 1 MiB in all |
| Scroll (`scroll`) | each tab's top-frame scroll position | |

Sizes are the bytes of the state as it is sent (UTF-8 JSON). The state stays
within the fork's existing 16 MiB limit: when it would not fit, the largest
tab's IndexedDB and fields are left out first. Page state over a limit is
left out and reported (`limit`); it never fails the fork, which starts with
its cookies, tabs and DOM storage.

Cookies, DOM storage and IndexedDB are in place before a fork's tab loads its
page, so the page's own code finds them on its first read; a site that keeps
its sign-in in IndexedDB (Firebase Auth does) comes up signed in. Fields and
the scroll position are set after the tab has loaded, with up to 5 s for the
load and a further second for fields that the page's script renders. They are
set only when the fork's tab shows the same origin and path as the source's;
a field that is not there is skipped.

### Form fields

Form fields are carried only when `carry` names `"forms"`. Every field's value
is set first; then each text input and text area that changed gets one
`input` event, as typing sends. Selects, checkboxes and radio buttons get no
event, and no field gets `change`, focus, blur or a submit. A page whose own
code reacts to the restored fields (saving a draft, checking a code) does so
in every fork, against the same server-side session as the source.

A field that may hold a secret is never read. That is any input of type
`password`, `file` or `hidden`, and any field

- whose `autocomplete` attribute (split on spaces, any case) holds `off`,
  `current-password`, `new-password`, `one-time-code` or a token starting with
  `cc-` (card fields);
- that has no `autocomplete` of its own while its form has
  `autocomplete="off"`;
- that has the attribute `data-openbase-skip`;
- in a form holding a text input without `autocomplete` whose name, id,
  placeholder or label says it is a password (`pass`, `pwd`, or exactly
  `pw`): a password a show-password toggle revealed cannot be told apart from
  other text, so every field of that form stays behind.

Such fields are counted in `skipped` with the reason `sensitive`, without
their names or values.

IndexedDB values keep their type: `undefined`, `NaN`, `-0`, `Infinity`,
`bigint`, `Date`, `RegExp`, `ArrayBuffer`, typed arrays and `DataView`, `Blob`
and `File`, `Map`, `Set`, sparse arrays, nested combinations and shared or
circular references come back as they were, as do keys of every kind. Other
values (for example `Boolean` objects, `Error`s, or arrays with extra
properties) are left out and reported as `unsupported`, never changed.

## What a fork does not carry

- **JavaScript memory.** Each tab loads its URL again, so variables, timers and
  anything the page kept only in memory start over.
- **Open connections.** WebSockets, streams and requests in flight are not
  copied; the fork's page opens its own.
- **Other storage.** iframe storage, Cache Storage, service workers and the
  File System API stay behind, as do the fields that may hold a secret
  ([Form fields](#form-fields)) and fields inside iframes or shadow roots.
- **Server state.** Forks share the source's cookies, so they share its
  server-side session: signing out, emptying a cart or using a one-time token in
  one fork is seen by every fork and by the source.

## How the state is read and written

The agent in each sandbox reads the source's state over CDP and writes it into
each fork's browser before the fork is reported running. Nothing of the site's
code is run or trusted by the agent:

- Cookies and DOM storage go through CDP's storage domains, and the page the
  storage is written under is one the agent answers itself, so no request
  leaves the sandbox before the real URL loads.
- IndexedDB, fields and scroll are read and written by fixed scripts that run
  in an isolated world of the tab: whatever the page did to its own globals
  (`indexedDB`, `JSON`, `Array.prototype`, `Object.prototype`) is not what the
  scripts see, and the page cannot see them. The data goes in as an argument and
  comes back as text the agent treats as data; no script is built from page
  data. DOM methods a page could shadow with named elements are read from the
  prototypes.
- Every tab's URL and DOM storage are read first. The page state is read
  after, four tabs at a time, each tab within 3 s (and within the read's own
  10 s): a tab whose page does not answer in time keeps its URL and storage,
  and its page state is reported `timeout`. The script that reads it stops on
  its own at that deadline, between object stores and between batches of 500
  records, and closes each database it opened, and at once when the page
  itself upgrades or deletes that database. A read the page is blocking (for
  example behind its own long IndexedDB transaction) ends when the page lets
  it go.
