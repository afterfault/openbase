# Admin API

OpenBase extras for operators and the dashboard. They are not part of the Browserbase API and are disabled until `OPENBASE_ADMIN_KEY` is set. Authenticate with `Authorization: Bearer <admin key>`. Project API keys are not accepted here.

| Operation | Body | Response |
| --- | --- | --- |
| `GET /v1/x/admin/projects` | | Every project with `liveSessions` |
| `POST /v1/x/admin/projects` | `{"name", "concurrency"?, "defaultTimeout"?}` | `201` project |
| `PATCH /v1/x/admin/projects/{id}` | Any of `name`, `concurrency` (1 to 100000), `defaultTimeout` (60 to 21600 s) | Project |
| `GET /v1/x/admin/projects/{id}/keys` | | `[{id, projectId, name, createdAt}]` |
| `POST /v1/x/admin/projects/{id}/keys` | `{"name"?}` | `201` key metadata plus `key`, the plaintext secret, shown only this once |
| `DELETE /v1/x/admin/keys/{keyId}` | | `204`; requests with the key fail at once |
| `GET /v1/x/admin/projects/{id}/safe-actions` | | `{projectId, minimum, source}`: the [minimum hold policy](#minimum-hold-policy) new sessions get, and where it comes from (`project`, `server` or `none`) |
| `PUT /v1/x/admin/projects/{id}/safe-actions` | `{"mode", "rules"?, "allowMcpApprove"?, "allowOnTimeoutApprove"?}` | As `GET`; `400` for an unknown field or an invalid policy |
| `DELETE /v1/x/admin/projects/{id}/safe-actions` | | `204`; the server's `OPENBASE_SAFE_ACTIONS_MINIMUM`, if set, applies again |
| `DELETE /v1/x/admin/projects/{id}?force=true` | | `204` once the project and everything in it are gone; `409` while it has live sessions and `force` is not `true`; `400` for the default project; `503` if its sessions or sandboxes did not end in time or some of its files could not be removed (repeat the call) |

Lowering a project's concurrency does not end running sessions; it applies to the next admission. The bootstrap key is reinstalled on every start while `OPENBASE_BOOTSTRAP_API_KEY` is set, so remove that setting before revoking it.

```sh
curl -s -H "Authorization: Bearer $OPENBASE_ADMIN_KEY" -H 'Content-Type: application/json' \
  -d '{"name":"ci"}' http://127.0.0.1:8080/v1/x/admin/projects/$PROJECT/keys
```

## Deleting a project

`DELETE /v1/x/admin/projects/{id}` removes a project and everything stored for it: sessions and their logs, recordings and their rendered videos, downloads, HAR files and resource maps, contexts, crash reports, stats, runs, inboxes, MCP artifacts, visual baselines, extensions, labels, navigation policies, checkpoints, Web Bot Auth signing keys and settings, and API keys, in Postgres and blob storage.

- Without `force=true` it refuses with `409` while any session is `PENDING` or `RUNNING` and changes nothing. With `force=true` it first revokes the project's keys and closes admission, fails its unfinished function builds and invocations and removes their containers, then releases every live session (ending them as a release does, whichever replica runs them), waits up to 30 s for their sandboxes to go (removing any left after that) and only then deletes.
- Once it starts, nothing can be added to the project: a database trigger refuses new rows of every kind (keys, sessions, contexts, labels, secrets, webhooks, functions and the rest) with `404`, including writes that were already in flight. The project is gone from listings, edits, key lists and admission, and its recording and video links stop working.
- It runs to the end even if the client disconnects, deleting rows in committed batches. It is idempotent: repeating the call resumes a deletion that was interrupted (a restart, a `503`) where it stopped, or returns `204` when it is done. An unknown project is `404`.
- The default project (the one that holds `OPENBASE_BOOTSTRAP_API_KEY`) cannot be deleted.
- Each deletion is audit-logged in the control plane's log (`audit: project deletion started` or `resumed`, `audit: project deleted` with the counts, and `audit: project deletion refused` for a `409` or `400`), naming the admin key's client address, and kept as a row in `project_deletions` (project ID and name, forced, live sessions ended, start and finish times, every row removed, cascaded ones included).
- The metering ledger (`usage_events`) keeps its rows for the project and its sessions: it is append-only by design, and holds only IDs, event kinds, times and counts.
- Modal memory snapshots behind checkpoints are not deleted: Modal's SDK has no call for it, so they stay until Modal expires them. Function bundles are content-addressed and shared, and are left to the function blob sweep.

```sh
curl -s -X DELETE -H "Authorization: Bearer $OPENBASE_ADMIN_KEY"   "http://127.0.0.1:8080/v1/x/admin/projects/$PROJECT?force=true"
```

## MCP settings

`GET /v1/x/admin/projects/{id}/mcp` returns `{"projectId": "...", "evaluate": false}`. `PUT` with `{"evaluate": true}` lets the project's MCP clients run the `evaluate` tool (arbitrary JavaScript in their pages); it is off by default. See [mcp.md](mcp.md).

`GET /v1/x/admin/projects/{id}/site-atlas` returns `{"projectId": "...", "shareGroup": ""}`. `PUT` with `{"shareGroup": "team-a"}` puts the project in a site atlas share group: projects in the same group read each other's site atlas entries. `""` takes it out. See [site-atlas.md](site-atlas.md#sharing).

## Minimum hold policy

`PUT /v1/x/admin/projects/{id}/safe-actions` sets the least safe-action hold every
new session of the project gets, whatever its own `browserSettings.safeActions`
says. Sessions are usually created by the agent with the project API key, so this
is the setting the agent cannot loosen: the project key gets `401` here.

```sh
curl -s -X PUT -H "Authorization: Bearer $OPENBASE_ADMIN_KEY" \
  -d '{"mode":"hold","allowMcpApprove":false}' \
  http://127.0.0.1:8080/v1/x/admin/projects/$PROJECT/safe-actions
# {"projectId":"...","minimum":{"mode":"hold","allowMcpApprove":false,"allowOnTimeoutApprove":false},"source":"project"}
```

`mode` is `off`, `hold` or `block`; `rules` take the session rules' form;
`allowMcpApprove` and `allowOnTimeoutApprove` (both `false` by default) let
sessions set `mcpApprove` and `onTimeout: approve`. A project's own minimum replaces
the server's `OPENBASE_SAFE_ACTIONS_MINIMUM`; without either, sessions choose their
own holds. Changes apply to sessions created afterwards. How sessions are merged
with it: [safe-actions.md](safe-actions.md#project-minimum).
