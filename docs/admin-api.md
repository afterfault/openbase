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

Lowering a project's concurrency does not end running sessions; it applies to the next admission. The bootstrap key is reinstalled on every start while `OPENBASE_BOOTSTRAP_API_KEY` is set, so remove that setting before revoking it.

```sh
curl -s -H "Authorization: Bearer $OPENBASE_ADMIN_KEY" -H 'Content-Type: application/json' \
  -d '{"name":"ci"}' http://127.0.0.1:8080/v1/x/admin/projects/$PROJECT/keys
```

## MCP settings

`GET /v1/x/admin/projects/{id}/mcp` returns `{"projectId": "...", "evaluate": false}`. `PUT` with `{"evaluate": true}` lets the project's MCP clients run the `evaluate` tool (arbitrary JavaScript in their pages); it is off by default. See [mcp.md](mcp.md).
