# Runs: eval and agent run records

OpenBase-only API (under `/v1/x/`). A **run** is one attempt by a coding agent or
eval harness at a task. A run records the task, the model, ordered **steps** (tool
calls, CDP commands, notes, with timing and optional screenshots), an outcome, a
score and the cost. External graders attach **verdicts**. A run may be attached to a
browser session, and the dashboard shows its steps beside that session's recording.

All routes use the usual API-key auth (`X-BB-API-Key` or `Authorization: Bearer`;
the admin key with `X-OpenBase-Project` also works). Verdict routes also accept a
per-run grader token (see below). Errors use the standard envelope
`{"statusCode": <int>, "error": "<reason>", "message": "<text>"}`.

## Objects

### Run

| Field | Type | Notes |
| --- | --- | --- |
| `id` | string | Assigned by the server |
| `projectId` | string | |
| `sessionId` | string, optional | Browser session the run is attached to. Not a foreign key: purged sessions leave the run intact |
| `source` | `"api"` \| `"mcp"` | `api` for runs created over REST, `mcp` for runs the MCP server records |
| `task`, `model` | string | May be empty |
| `status` | string | `running` until ended, then one of `completed`, `passed`, `failed`, `error`, `aborted` |
| `outcome` | string, optional | Free text from the agent |
| `score` | number, optional | 0 to 1 |
| `cost` | object, optional | `{"usd"?: number, "inputTokens"?: int, "outputTokens"?: int}` |
| `metadata` | object, optional | Any JSON object, at most 16 KiB |
| `stepCount` | int | |
| `startedAt`, `updatedAt` | RFC 3339 | |
| `endedAt` | RFC 3339, optional | Set when the status leaves `running` |

Status meanings: `completed` means the run ended normally with no pass or fail
judgement (for example an MCP client disconnected without ending the run);
`passed`/`failed` are the agent's own judgement; `error` means the agent or
harness failed; `aborted` means it was stopped.

### Step

| Field | Type | Notes |
| --- | --- | --- |
| `runId` | string | |
| `seq` | int | 1-based, assigned by the server in arrival order, gapless per run |
| `kind` | `"tool"` \| `"cdp"` \| `"note"` | Defaults to `tool` |
| `name` | string | Tool or CDP method name, 1 to 256 bytes |
| `sessionId` | string, optional | Defaults to the run's session |
| `input`, `output` | any JSON, optional | At most 64 KiB each; `null` is treated as absent |
| `error` | string, optional | Non-empty marks the step failed |
| `startedAt` | RFC 3339 | Defaults to the time the server received the step |
| `durationMs` | int | 0 to 604800000 |
| `screenshotId` | string, optional | ID of a screenshot in `mcp_artifacts`, served at `GET /v1/x/artifacts/{id}` |

### Verdict

`{"id", "runId", "grader"?, "passed"?, "score"?, "reason"?, "details"?, "createdAt"}`.
`passed` is a boolean, `score` 0 to 1, `details` any JSON up to 64 KiB. A verdict
needs `passed`, `score` or both. A run can have any number of verdicts, and they are
accepted before or after the run ends.

## Routes

| Method and path | Body | Success |
| --- | --- | --- |
| `POST /v1/x/runs` | `{sessionId?, task?, model?, metadata?}` | `201` Run plus `graderUrl` |
| `GET /v1/x/runs?sessionId=&status=&cursor=&limit=` | | `200 {"runs": [Run], "nextCursor"?}` |
| `GET /v1/x/runs/{id}` | | `200` Run plus `graderUrl` and `verdicts` (omitted when empty) |
| `PATCH /v1/x/runs/{id}` | `{status?, outcome?, score?, cost?, metadata?, sessionId?}` | `200` Run |
| `POST /v1/x/runs/{id}/steps` | Step without `runId` and `seq` | `201` Step |
| `GET /v1/x/runs/{id}/steps?after=&limit=` | | `200 {"steps": [Step], "nextAfter"?}` |
| `POST /v1/x/runs/{id}/verdicts[?token=]` | `{grader?, passed?, score?, reason?, details?}` | `201` Verdict |
| `GET /v1/x/runs/{id}/verdicts[?token=]` | | `200 {"verdicts": [Verdict]}` |
| `GET /v1/x/runs/{id}/export` | | `200` `application/x-ndjson` |

Details:

- **Create.** `sessionId`, when given, must name a session of the project, else
  `404` ("session … was not found in this project"). The run starts as `running`.
- **List.** Newest first. `limit` is 1 to 200 (default 50). `cursor` is the
  `nextCursor` of the previous page (a run ID); an unknown cursor is `400`.
  `status` must be one of the statuses above.
- **PATCH.** Only the fields present change. Setting `status` to anything but
  `running` ends the run and sets `endedAt`. Changing the status of an ended run is
  `409`. `outcome`, `score`, `cost`, `metadata` and `sessionId` stay writable after
  the run ends, so late cost or a final score can be recorded. `cost` and `metadata`
  replace the stored value as a whole. `sessionId: ""` detaches the run. An empty
  body is `400`.
- **Steps.** Adding a step to an ended run is `409`. Steps are listed in `seq`
  order after `after` (default 0); `limit` is 1 to 1000 (default 100). When a page
  is full, `nextAfter` is the `after` value for the next page.
- **Export.** Streams JSON lines, paging through steps on the server:

  ```
  {"type":"run", ...Run fields}
  {"type":"step", ...Step fields}        one per step, in seq order
  {"type":"verdict", ...Verdict fields}  one per verdict, oldest first
  ```

  If the export fails after it started, the last line is
  `{"type":"error","message":"export interrupted; retry the request"}`.

## Validation

Request bodies are a single JSON object (at most 512 KiB). Unknown fields are
rejected and the message names the field and the allowed ones, for example
`unknown field "nmae"; allowed fields: kind, name, sessionId, …`. Other `400`s:
a wrong JSON type (`score must be a number`), a status not in the list, a score
outside 0 to 1, a negative cost, `metadata` that is not an object or exceeds 16 KiB,
`input`/`output`/`details` over 64 KiB, text over 16 KiB (`task`, `outcome`,
`error`, `reason`; `model` and `grader` 200 bytes), NUL characters in text, an
invalid `startedAt`, and IDs that are not 1 to 128 letters, digits, `-` or `_`.

## Grader token flow

`POST /v1/x/runs` returns
`graderUrl = <OPENBASE_PUBLIC_URL>/v1/x/runs/{id}/verdicts?token=<token>`. The token
is an HMAC of the run ID under the server's secret key (domain `grader:`), so it
cannot be used for any other run or any other route, and it needs no API key.
Hand the URL to an external grader, which posts verdicts to it (and may `GET` it to
read them). The token is stateless and recomputable, so it is also shown on
`GET /v1/x/runs/{id}`. It is accepted while the run is running and until 30 days
after the run's `endedAt`; after that it is `403` and verdicts need an API key.
Rotating `OPENBASE_SECRET_KEY` invalidates every grader token. A wrong token is
`401`.

## MCP auto-recording

The MCP server records through the same store calls the REST API uses:

| MCP event | Store call | Result |
| --- | --- | --- |
| Run starts (explicitly or on the first tool call) | `CreateRun` with `source: "mcp"` and the session the client uses | Run with status `running` |
| Every MCP tool call | `AddStep` with `kind: "tool"`, `name` = tool name, `input` = arguments, `output` = result, `error` = tool error text, `startedAt` and `durationMs` measured around the call | Next `seq` |
| A screenshot the tool produced | The step's `screenshotId` = the `mcp_artifacts` ID | Thumbnail in the dashboard |
| Run ends (`run_end` with a verdict) | `UpdateRun` with `status` `passed`/`failed`/`error`/`aborted`, outcome, score, cost | `endedAt` set |
| Client disconnects without ending | `UpdateRun` with `status: "completed"` | `endedAt` set |
| Run left running (server restarted, client gone) | `AbandonRuns` at startup and every 10 minutes: `mcp` runs idle 2 hours, `api` runs idle 24 hours | `aborted`, outcome `abandoned: no activity`, `endedAt` set |

Step inputs and outputs are redacted before they are stored: values typed into
password or secret-looking fields become `[N chars]`, and signing keys, handoff,
artifact and grader tokens and URL signatures become `[redacted]` (see
[docs/mcp.md](../docs/mcp.md#eval-runs)).

Steps on an ended run return `ErrRunEnded` (`409` over REST), so a late tool
result after the run ended is dropped rather than reopening it.

## Dashboard

The session page (`#/p/<project>/s/<session>`) shows a Runs panel beside the recording
or live view. It lists the session's runs, and for the selected run shows the status,
outcome, score, cost, verdicts and a timeline of steps (duration bars relative to the
run, failed steps highlighted, screenshot thumbnails that open larger). It polls every
3 seconds while a run is `running`. After the session ends, clicking a step seeks the
recording to the step's `startedAt`.
