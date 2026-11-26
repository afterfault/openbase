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
| `DELETE /v1/x/admin/projects/{id}?force=true` | | `204` once the project and everything in it are gone; `409` while it has live sessions and `force` is not `true`; `400` for the default project; `503` if its sessions did not end within a minute (repeat the call) |

Lowering a project's concurrency does not end running sessions; it applies to the next admission. The bootstrap key is reinstalled on every start while `OPENBASE_BOOTSTRAP_API_KEY` is set, so remove that setting before revoking it.

```sh
curl -s -H "Authorization: Bearer $OPENBASE_ADMIN_KEY" -H 'Content-Type: application/json' \
  -d '{"name":"ci"}' http://127.0.0.1:8080/v1/x/admin/projects/$PROJECT/keys
```

## Deleting a project

`DELETE /v1/x/admin/projects/{id}` removes a project and everything stored for it: sessions and their logs, recordings, replays, downloads, HAR files and resource maps, contexts, crash reports, stats, runs, inboxes, MCP artifacts, visual baselines, extensions, labels, navigation policies, checkpoints and API keys, in Postgres and blob storage.

- Without `force=true` it refuses with `409` while any session is `PENDING` or `RUNNING` and changes nothing. With `force=true` it first revokes the project's keys and closes admission, then releases every live session (ending them as a release does, whichever replica runs them) and only then deletes.
- It is idempotent: once it starts, the project is gone from listings, key creation and admission, and repeating the call resumes a deletion that was interrupted (a crash, a `503`) or returns `204` when it is done. An unknown project is `404`.
- The default project (the one that holds `OPENBASE_BOOTSTRAP_API_KEY`) cannot be deleted.
- Each deletion is audit-logged in the control plane's log (`audit: project deletion started`, `audit: project deleted` with the counts) and kept as a row in `project_deletions` (project ID and name, forced, live sessions ended, start and finish times, rows removed).
- Modal memory snapshots behind checkpoints are not deleted: Modal's SDK has no call for it, so they stay until Modal expires them. Function bundles are content-addressed and shared, and are left to the function blob sweep.

```sh
curl -s -X DELETE -H "Authorization: Bearer $OPENBASE_ADMIN_KEY"   "http://127.0.0.1:8080/v1/x/admin/projects/$PROJECT?force=true"
```

## MCP settings

`GET /v1/x/admin/projects/{id}/mcp` returns `{"projectId": "...", "evaluate": false}`. `PUT` with `{"evaluate": true}` lets the project's MCP clients run the `evaluate` tool (arbitrary JavaScript in their pages); it is off by default. See [mcp.md](mcp.md).
