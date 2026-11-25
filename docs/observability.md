# Observability

OpenBase records what happens in each session's browser and keeps it for `OPENBASE_RETENTION_DAYS` after the session ends. Operator-side traces, metrics and logs of the control plane itself (OpenTelemetry) are in [telemetry.md](telemetry.md).

![A session in the dashboard: live view and agent runs](media/demos/session-live-view.png)

![After the session ends: the replay player](media/demos/replay.png)

## Live view

`GET /v1/sessions/{id}/debug` returns `debuggerFullscreenUrl` and per-page `debuggerUrl` links. Each opens `/live/{id}` on the public URL with the session's signing key in the query string. The page shows the browser as a stream of screenshots and forwards mouse, wheel, keyboard and paste input. It has tabs for open pages; `navbar=false` hides them, which suits an embedded `<iframe>`.

- The viewer connects to the control plane, not the CDP gateway, so a person watching never counts as a session client and never keeps a session alive.
- It can only send screencast, input and navigation commands. `Runtime.evaluate`, cookies, storage, downloads and target control are refused.
- The WebSocket (`/live/{id}/ws`) accepts browsers only from the public URL's origin and the origins in `OPENBASE_LIVE_ALLOWED_ORIGINS`; any other `Origin` gets `403` before the link is checked. The viewer page is served from the public URL, so embedding it in an `<iframe>` on any site needs no configuration. Clients that send no `Origin` (scripts, SDKs) are allowed and authenticated by the link.
- The signing key is the only credential. Anyone holding the link can watch and control the page until the session ends, so share it only as you would a connect URL.

## Recording

With `browserSettings.recordSession: true` the session agent injects rrweb 1.1.3 into every top-level page in an isolated world, where page scripts cannot see or tamper with it. `GET /v1/sessions/{id}/recording` returns the events in the SDK's legacy shape: `[{data, sessionId, timestamp, type}]`. Replay them with `rrweb-player`.

## Replays and MP4 downloads

Recorded sessions also capture each page as screencast frames (JPEG, up to 1280 px, at most 5 per second). After the session ends, the control plane renders every page to H.264 HLS with ffmpeg and deletes the frames.

- `GET /v1/sessions/{id}/replays` lists rendered pages: `{pages: [{pageId, url, startTimeMs, endTimeMs}], pageCount}`. It is empty until rendering finishes, usually within seconds.
- `GET /v1/sessions/{id}/replays/{pageId}` returns the page's HLS VOD playlist. Segment URLs carry a signed token, so a standard player (Safari, hls.js, ffplay) can fetch them without the API key.
- `POST /v1/sessions/{id}/recording/downloads` asks for one MP4 per page and returns 202. `GET /v1/sessions/{id}/recording/downloads` shows each page's status (`PENDING`, `COMPLETED`, `FAILED`) and a signed `downloadUrl`. It returns 409 while the session runs and 422 if the session was not recorded.

Signed media links stay valid until retention removes the session's data, so share them only as you would the data itself. Rendering runs in one worker per control plane; interrupted renders resume after a restart.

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
