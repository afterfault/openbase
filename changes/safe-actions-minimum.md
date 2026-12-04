### Safe actions

- A project can have a minimum hold policy that sessions cannot loosen: `PUT /v1/x/admin/projects/{id}/safe-actions` with the admin key (the project API key gets 401), or `OPENBASE_SAFE_ACTIONS_MINIMUM` for every project without its own. With `{"mode":"hold"}`, a session created with no `safeActions`, with `mode: off` or with allow rules still holds what the minimum holds, and its own rules can only add holds. Sessions that set `mcpApprove` or `onTimeout: approve` are refused with 403 unless the minimum allows them (`allowMcpApprove`, `allowOnTimeoutApprove`). Without a minimum nothing changes. See [docs/safe-actions.md](../docs/safe-actions.md#project-minimum).
- `openbase up` says how to require holds in every session.
