# Browserbase API coverage

Every operation in Browserbase's v1 API, what OpenBase does with it, and when.
The source is `spec/browserbase/openapi.yaml` (Browserbase's published reference)
plus three operations that exist only in the official SDKs
(`@browserbasehq/sdk` 2.28.0, `browserbase` for Python), marked *SDK*.

The conformance suite fails if an operation in the vendored spec is missing from
this table, so upstream additions cannot slip by unnoticed.

Status: **planned** (in a phase, not built yet), **partial** (built, with the
listed gaps), **done** (passes its conformance tests), **won't** (out of scope,
returns `404` like an unknown route).

## Sessions

| Operation | Phase | Status | Notes |
| --- | --- | --- | --- |
| `POST /v1/sessions` | 0 | planned | `browserSettings.viewport`, `extensionId`, `timeout`, `keepAlive`, `userMetadata`, `region`, `projectId` in Phase 0. `context` in Phase 1, `proxies` (external) in Phase 1, `blockAds` and `solveCaptchas` in Phase 2. Unsupported settings are rejected with `400`, never silently ignored. |
| `GET /v1/sessions` | 0 | planned | `status` filter in Phase 0; `q` (user metadata query) in Phase 1. |
| `GET /v1/sessions/{id}` | 0 | planned | |
| `POST /v1/sessions/{id}` | 0 | planned | `status: REQUEST_RELEASE` releases the session. |
| `GET /v1/sessions/{id}/debug` | 0 | planned | `wsUrl` and `pages` are live in Phase 0. `debuggerUrl` and `debuggerFullscreenUrl` point at the live view, which ships in Phase 1. |
| `GET /v1/sessions/{id}/logs` | 0 | planned | CDP command and response log captured by the gateway. |
| `PUT /v1/sessions/{id}/labels` | 1 | planned | |
| `POST /v1/sessions/{id}/uploads` | 1 | planned | |
| `GET /v1/sessions/{id}/downloads` *SDK* | 1 | planned | Zip of the session's downloads. |
| `GET /v1/sessions/{id}/recording` *SDK* | 1 | planned | rrweb events, the format the SDK types describe. |
| `GET /v1/sessions/{id}/replays` | 1 | planned | Page metadata with HLS playlist URLs, rendered from screencast frames. |
| `GET /v1/sessions/{id}/replays/{pageId}` | 1 | planned | HLS VOD playlist. |
| `POST /v1/sessions/{id}/recording/downloads` | 1 | planned | MP4 per page, assembled asynchronously. |
| `GET /v1/sessions/{id}/recording/downloads` | 1 | planned | |

## State, files and extensions

| Operation | Phase | Status | Notes |
| --- | --- | --- | --- |
| `POST /v1/extensions` | 0 | planned | Stagehand 4 uploads its own extension on every launch, so this is required for the Phase 0 gate. |
| `GET /v1/extensions/{id}` | 0 | planned | |
| `DELETE /v1/extensions/{id}` | 0 | planned | |
| `POST /v1/contexts` | 1 | planned | Returns the encryption fields for compatibility; `uploadUrl` is a non-functional sentinel, as on Browserbase. |
| `GET /v1/contexts/{id}` | 1 | planned | |
| `PUT /v1/contexts/{id}` *SDK* | 1 | planned | Same deprecated upload response as create. |
| `DELETE /v1/contexts/{id}` | 1 | planned | |
| `GET /v1/downloads` | 1 | planned | |
| `GET /v1/downloads/{id}` | 1 | planned | Metadata or file content, chosen by `Accept`. |
| `DELETE /v1/downloads/{id}` | 1 | planned | |
| `POST /v1/certificates` | 1 | planned | CA certificates for proxies that intercept TLS. |
| `GET /v1/certificates` | 1 | planned | |
| `GET /v1/certificates/{id}` | 1 | planned | |
| `DELETE /v1/certificates/{id}` | 1 | planned | |

## Organization

| Operation | Phase | Status | Notes |
| --- | --- | --- | --- |
| `GET /v1/projects` | 0 | planned | |
| `GET /v1/projects/{id}` | 0 | planned | |
| `GET /v1/projects/{id}/usage` | 1 | planned | `browserMinutes` and `proxyBytes`. |
| `POST /v1/labels` | 1 | planned | |
| `GET /v1/labels` | 1 | planned | |
| `PATCH /v1/labels/{labelId}` | 1 | planned | |
| `DELETE /v1/labels/{labelId}` | 1 | planned | |
| `POST /v1/navigation-policies` | 2 | planned | Domain allow and deny lists. |
| `GET /v1/navigation-policies` | 2 | planned | |
| `GET /v1/navigation-policies/{id}` | 2 | planned | |
| `PATCH /v1/navigation-policies/{id}` | 2 | planned | |
| `DELETE /v1/navigation-policies/{id}` | 2 | planned | |
| `POST /v1/webhooks` | 4 | planned | Ships with Functions. |
| `GET /v1/webhooks` | 4 | planned | |
| `GET /v1/webhooks/{id}` | 4 | planned | |
| `PATCH /v1/webhooks/{id}` | 4 | planned | |
| `DELETE /v1/webhooks/{id}` | 4 | planned | |
| `POST /v1/webhooks/{id}/secret` | 4 | planned | |

## Layers above the browser

| Operation | Phase | Status | Notes |
| --- | --- | --- | --- |
| `POST /v1/fetch` | 4 | planned | |
| `POST /v1/search` | 4 | planned | Needs a search backend the operator configures. |
| `GET /v1/functions` | 4 | planned | |
| `GET /v1/functions/builds` | 4 | planned | |
| `GET /v1/functions/builds/{id}` | 4 | planned | |
| `GET /v1/functions/builds/{id}/logs` | 4 | planned | |
| `GET /v1/functions/invocations/{id}` | 4 | planned | |
| `GET /v1/functions/invocations/{id}/logs` | 4 | planned | |
| `GET /v1/functions/versions/{id}` | 4 | planned | |
| `GET /v1/functions/versions/{id}/invocations` | 4 | planned | |
| `GET /v1/functions/{id}` | 4 | planned | |
| `POST /v1/functions/{id}/invoke` | 4 | planned | |
| `POST /v1/functions/{id}/secrets` | 4 | planned | |
| `GET /v1/functions/{id}/secrets` | 4 | planned | |
| `DELETE /v1/functions/{id}/secrets/{secretId}` | 4 | planned | |
| `GET /v1/functions/{id}/versions` | 4 | planned | |
| `POST /v1/secrets` | 4 | planned | Only meaningful with Functions. |
| `GET /v1/secrets` | 4 | planned | Only meaningful with Functions. |
| `GET /v1/secrets/keypair` | 4 | planned | Only meaningful with Functions. |
| `DELETE /v1/secrets/{id}` | 4 | planned | Only meaningful with Functions. |
| `GET /v1/secrets/{id}` | 4 | planned | Only meaningful with Functions. |
| `PATCH /v1/secrets/{id}` | 4 | planned | Only meaningful with Functions. |
| `POST /v1/agents` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `GET /v1/agents` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `GET /v1/agents/runs` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `POST /v1/agents/runs` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `GET /v1/agents/runs/{runId}` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `GET /v1/agents/runs/{runId}/messages` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `POST /v1/agents/runs/{runId}/resume` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `POST /v1/agents/runs/{runId}/stop` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `DELETE /v1/agents/{agentId}` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `GET /v1/agents/{agentId}` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `PATCH /v1/agents/{agentId}` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |

## Connect endpoints

| Surface | Phase | Status | Notes |
| --- | --- | --- | --- |
| `connectUrl` (`wss://<host>/?signingKey=...`) | 0 | planned | Playwright `connectOverCDP`, Puppeteer `connect`, raw CDP. |
| Legacy connect (`?apiKey=...&sessionId=...`) | 0 | planned | |
| `seleniumRemoteUrl` | 2 | planned | Until then the field is returned, and the endpoint answers `501` with an explanation. |
| Stagehand Model Gateway (`/v1/llm/responses`) | - | won't (for now) | Stagehand runs with the user's own model key. See `docs/DECISIONS.md`. |
