# Observability

OpenBase records what happens in each session's browser and keeps it for `OPENBASE_RETENTION_DAYS` after the session ends.

## Live view

`GET /v1/sessions/{id}/debug` returns `debuggerFullscreenUrl` and per-page `debuggerUrl` links. Each opens `/live/{id}` on the public URL with the session's signing key in the query string. The page shows the browser as a stream of screenshots and forwards mouse, wheel, keyboard and paste input. It has tabs for open pages; `navbar=false` hides them, which suits an embedded `<iframe>`.

- The viewer connects to the control plane, not the CDP gateway, so a person watching never counts as a session client and never keeps a session alive.
- It can only send screencast, input and navigation commands. `Runtime.evaluate`, cookies, storage, downloads and target control are refused.
- The signing key is the only credential. Anyone holding the link can watch and control the page until the session ends, so share it only as you would a connect URL.

## Recording

With `browserSettings.recordSession: true` the session agent injects rrweb 1.1.3 into every top-level page in an isolated world, where page scripts cannot see or tamper with it. `GET /v1/sessions/{id}/recording` returns the events in the SDK's legacy shape: `[{data, sessionId, timestamp, type}]`. Replay them with `rrweb-player`.

## Console and network logs

Every session records console calls and finished network requests (URL up to 2 KB, method, status, MIME type, timing, encoded size, error). `data:` URLs and bodies are not recorded.

| Endpoint | Returns |
| --- | --- |
| `GET /v1/x/sessions/{id}/console` | `{entries: [{pageId, level, text, timestamp, source?}], dropped}` |
| `GET /v1/x/sessions/{id}/network` | `{entries: [{pageId, requestId, url, method, resourceType, status, mimeType, startedAt, durationMs, encodedBytes, errorText?, fromCache?}], dropped}` |

Both are authenticated like the rest of the API and limited to the caller's project. Each returns at most 50,000 entries.

## Limits and retention

- The agent buffers up to 32 MB of recording and 4 MB each of console and network data between uploads, which happen every 2 seconds and when the session ends. Beyond that it drops events and reports the count as `dropped`.
- `OPENBASE_OBSERVE_MAX_BYTES` (default `256m`) caps what one session stores. Once reached, the agent stops collecting.
- `OPENBASE_RETENTION_DAYS` (default `30`, `0` keeps data forever) removes recordings, console and network logs, downloads and CDP logs of sessions that ended earlier. Session records stay.
