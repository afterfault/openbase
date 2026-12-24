# Observability

OpenBase records what happens in each session's browser and keeps it for `OPENBASE_RETENTION_DAYS` after the session ends. Operator-side traces, metrics and logs of the control plane itself (OpenTelemetry) are in [telemetry.md](telemetry.md); the targets a deployment is held to, and how each is measured, are in [slo.md](slo.md).

![A session in the dashboard: live view and agent runs](media/demos/session-live-view.png)

![After the session ends: the recording player](media/demos/replay.png)

## Live view

`GET /v1/sessions/{id}/debug` returns `debuggerUrl`, `debuggerFullscreenUrl` and per-page `debuggerUrl` links. Each opens `/live/{id}` on the public URL with a signed `live` token in the query string, never the session's signing key. The page shows the browser as a stream of screenshots and forwards mouse, wheel, keyboard and paste input. It has tabs for open pages, shown when there is more than one (`navbar=true` always shows them, `navbar=false` never), which suits an embedded `<iframe>`.

- The viewer asks for frames as binary WebSocket messages (`frames=bin`): a 4-byte big-endian length, a JSON header with the frame's `sessionId` and `metadata`, then the JPEG. The server acknowledges each such frame to the browser once it has written it to the viewer, so the next frame is on its way while this one crosses the network. Clients that leave `frames` out get Chromium's JSON `Page.screencastFrame` messages and acknowledge them themselves, as before.
- `fit=1` (the handoff page sets it when the person may send input) lets the viewer send `Emulation.setDeviceMetricsOverride` with the window's size in CSS pixels, 200 to 3840 wide and 200 to 2160 high (`deviceScaleFactor` 0 keeps the browser's own; other fields are dropped). The page is laid out at that size until the viewer's connection closes. A watch-only link cannot send it.

- The viewer connects to the control plane, not the CDP gateway, so a person watching never counts as a session client and never keeps a session alive.
- It can only send screencast, input and navigation commands. `Runtime.evaluate`, cookies, storage, downloads and target control are refused.
- The WebSocket (`/live/{id}/ws`) accepts browsers only from the public URL's origin and the origins in `OPENBASE_LIVE_ALLOWED_ORIGINS`; any other `Origin` gets `403` before the link is checked. The viewer page is served from the public URL, so embedding it in an `<iframe>` on any site needs no configuration. Clients that send no `Origin` (scripts, SDKs) are allowed and authenticated by the link.
- By default the links are control links: they can watch and send input. `GET /v1/sessions/{id}/debug?access=view` (an OpenBase extension) returns the same fields as watch-only links: the viewer refuses input, and it cannot approve or reject held actions. A token works only for its own session; editing it (for example, turning a watch token into a control one) makes it invalid. The control link the MCP `live_view` tool gives the agent watches and sends input too, but it is the agent's: it cannot take control as a person, answer [passkey](passkeys.md) requests, or approve a held action unless the session's `safeActions.mcpApprove` lets the agent approve.
- A link opens a view for 15 minutes after it was issued. An open view renews its own token while it stays open, so a view that is already watching keeps working; a link pasted somewhere later does not. Call `/debug` again for fresh links.
- `POST /v1/x/sessions/{id}/links/revoke` (project API key) ends every live-view, recording and handoff link issued for the session so far. Open views close with code `4001`, open handoffs end, and new links from `/debug` work again. Other sessions' links are not affected. `POST /v1/x/links/revoke` does the same for every session of the project.
- The connect URL carries the session's signing key and works until the session ends. To cut off a leaked connect URL, release the session.
- `/live/{id}?signingKey=...` still works for clients that already hold the signing key (they can drive the browser over CDP anyway), but the API no longer hands out links of that form.

## Recording

With `browserSettings.recordSession: true` the session agent injects rrweb 1.1.3 into every top-level page in an isolated world, where page scripts cannot see or tamper with it. Form values are masked in the recording, and form fields are painted over in screencast frames; a session at the `strict` [privacy setting](privacy.md) records nothing. Everything stored is encrypted under the project's key ([encryption at rest](encryption-at-rest.md)). `GET /v1/sessions/{id}/recording` returns the events in the SDK's legacy shape: `[{data, sessionId, timestamp, type}]`. Play them back with `rrweb-player`.

## Recorded video and MP4 downloads

Recorded sessions also capture each page as screencast frames (JPEG, up to 1280 px, at most 5 per second). After the session ends, the control plane renders every page to H.264 HLS with ffmpeg and deletes the frames.

- `GET /v1/sessions/{id}/replays` lists rendered pages: `{pages: [{pageId, url, startTimeMs, endTimeMs}], pageCount}`. It is empty until rendering finishes, usually within seconds.
- `GET /v1/sessions/{id}/replays/{pageId}` returns the page's HLS VOD playlist. Segment URLs carry a signed token and an `expires` time one hour ahead, so a standard player (Safari, hls.js, ffplay) can fetch them without the API key. Fetch the playlist again for fresh links.
- `POST /v1/sessions/{id}/recording/downloads` asks for one MP4 per page and returns 202. `GET /v1/sessions/{id}/recording/downloads` shows each page's status (`PENDING`, `COMPLETED`, `FAILED`) and a signed `downloadUrl` that works for one hour; call the endpoint again for a fresh one. It returns 409 while the session runs and 422 if the session was not recorded.

Signed media links work for one hour; `POST /v1/x/sessions/{id}/links/revoke` ends them sooner. Share them only as you would the data itself. Rendering runs in one worker per control plane; interrupted renders resume after a restart.

## Console and network logs

Every session records console calls and finished network requests (URL up to 2 KB, method, status, MIME type, timing, encoded size, error). Each hop of a redirect is its own entry, with the redirect's status. `data:` URLs and bodies are not recorded.

| Endpoint | Returns |
| --- | --- |
| `GET /v1/x/sessions/{id}/console` | `{entries: [{pageId, level, text, timestamp, source?}], dropped}` |
| `GET /v1/x/sessions/{id}/network` | `{entries: [{pageId, requestId, url, method, resourceType, status, mimeType, startedAt, durationMs, encodedBytes, errorText?, fromCache?}], dropped}` |

Both are authenticated like the rest of the API and limited to the caller's project. Each returns at most 50,000 entries.

## Wire timing and "explain slow"

With `browserSettings.wireTiming: true` the network log gains a per-request breakdown, in milliseconds, with HAR's phase names:

| Phase | Meaning |
| --- | --- |
| `blocked` | Queued in the browser, plus any stall before the first network phase |
| `dns` | DNS lookup |
| `connect` | TCP connect, without TLS |
| `tls` | TLS handshake |
| `send` | Sending the request |
| `wait` | Time to first byte after sending |
| `receive` | Reading the body |

Phases a reused connection skipped are `0`. Each entry also gets `stallMs`, the longest gap between body chunks. The session also times every CDP command the agent and Chromium answer, so the gateway's own share can be told apart.

`GET /v1/x/sessions/{id}/explain-slow` explains where a session's time went. With no parameters it covers the whole session; `from` and `to` (RFC 3339 or Unix milliseconds) narrow the window, and `step=N` (1-based) or `step=slowest` covers one journaled CDP command (needs `logSession`, on by default). It returns:

- `network`: request count, how long at least one request was in flight (`busyMs`), summed phases, the same per host, and the slowest requests;
- `mainThread`: task and script time in the page's renderer, from the stats sampler (when `wireTiming` or `statsTimeline` is on);
- `browser`: time the agent and Chromium spent answering CDP commands;
- `gateway`: total time of journaled commands and `overheadMs`, OpenBase's own share (gateway time minus agent time, for commands measured at both ends). The journal keeps whole milliseconds, so each command's difference is off by up to 1 ms either way; they are summed with their sign so those errors cancel, and a negative total is shown as `0`;
- `flags`: `stall` (no bytes for over 1 s), `burst` (20 requests starting within 100 ms), `long_ttfb` (over 1 s) and `slow_dns` (over 200 ms), each with time, host and value.

The MCP tool `explain_slow` and `openbase explain-slow SESSION_ID [--step N|slowest] [--from T] [--to T] [--json]` print the same report as text. Without `wireTiming` the report still splits time by host and request, with a note that phases are missing.

`GET /v1/x/sessions/{id}/har` returns the network log as HAR 1.2 with these timings (`-1` for requests without them), plus `_resourceType`, `_error` and `_fromCache`. It holds no bodies, cookies or request headers. URLs have credentials removed and secret query parameters (`token`, `key`, `password` and the like) masked.

With `wireTiming` and `statsTimeline` both off, no timing stream, per-command timer or sampler runs. `wireTiming` on its own also starts the stats sampler, which the report's `mainThread` comes from. Crash reports need a little that always runs: `Inspector.enable` and target auto-attach on each page, and a ring of the last 50 CDP method names. The cost when on is in [benchmarks](benchmarks.md#wire-timing-overhead).

## Session stats timeline

With `browserSettings.statsTimeline: true` the agent samples the sandbox once a second: browser memory (`rssBytes`, the sandbox cgroup's usage), `cpuPercent`, the page's `jsHeapBytes`, open `targets`, and the renderer's task and script time. Agent events are lines with an `event` field in the same stream: `anchor` (the clock's start), `page_opened`, `page_closed` and `target_crashed`. Samples carry every field, zeros included; a page whose metrics cannot be read in a second keeps its last values. Every line carries `t`, milliseconds on the agent's monotonic clock since the session started, and `wall`, the Unix milliseconds of that instant, so samples line up with gateway commands and network requests.

`GET /v1/x/sessions/{id}/stats` returns `{enabled, samples: [...], gateway: [{wall, method, gatewayMs}], dropped}` (up to 100,000 samples and 20,000 gateway commands). The dashboard's session page draws it under **Stats**.

## Crash reports

OpenBase writes a private crash report when:

- a renderer crashes (`Target.targetCrashed` or `Inspector.targetCrashed`): kind `renderer`, and the session keeps running;
- Chromium exits on its own: kind `browser`;
- the sandbox is lost, killed for memory or fails (`BROWSER_CRASHED`, `OOM`, `LOST`, `RUNTIME` endings): kind `sandbox`, or the agent's `browser` report is completed with the ending.

A report holds the signal or exit code, Chromium's termination status, whether the kernel's OOM killer acted (`oom`), the sandbox's memory in use, peak and limit, the names of the last 50 CDP methods clients sent (names only), uptime (since Chromium started, or since a warm sandbox was claimed for the session), the browser image and the Chromium version. It never holds page content, URLs, cookies or command parameters.

- `GET /v1/x/crash-reports?sessionId=&limit=` lists the project's reports, newest first; `GET /v1/x/crash-reports/{id}` returns one.
- A session with a report shows the newest one's id as `crashReportId` in `GET /v1/x/sessions/{id}`, and the `session.ended` event of a session that ended badly carries it.
- The MCP tool `crash_reports` lists a session's reports.
- `OPENBASE_CRASH_REPORTS_KEEP` (default `100`) keeps the newest reports per project; older ones are deleted as new ones arrive, and a session whose report was deleted no longer shows its id. A target that crashes is reported once within 5 seconds, however many crash events Chromium sends for it. A sandbox can file at most 20 reports.

A sandbox report's method names come from the gateway's CDP log, so a session created with `logSession: false` has them only if a renderer report came first.

## Limits and retention

- The agent buffers up to 32 MB of recording and 4 MB each of console and network data between uploads, which happen every 2 seconds and when the session ends. Beyond that it drops events and reports the count as `dropped`.
- `OPENBASE_OBSERVE_MAX_BYTES` (default `256m`) caps what one session stores. Once reached, the agent stops collecting.
- The wire-timing, stats and resource-map streams have 4 MB queues each (60 MB for responses a record-mode session stores), uploaded on the same schedule and under the same per-session cap.
- `OPENBASE_RETENTION_DAYS` (default `30`, `0` keeps data forever) removes recordings, console and network logs, timing and stats streams, downloads and CDP logs of sessions that ended earlier. Maps recorded from those sessions are removed with them. Session records, uploaded resource maps and crash reports stay.

Pinning a session's responses for repeatable runs is described in [deterministic-runs.md](deterministic-runs.md).
