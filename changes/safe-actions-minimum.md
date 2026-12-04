### Safe actions

- A project can have a minimum hold policy that sessions cannot loosen: `PUT /v1/x/admin/projects/{id}/safe-actions` with the admin key (the project API key gets 401), or `OPENBASE_SAFE_ACTIONS_MINIMUM` for every project without its own. With `{"mode":"hold"}`, a session created with no `safeActions`, with `mode: off` or with allow rules still holds what the minimum holds, and its own rules can only add holds. Sessions that set `mcpApprove` or `onTimeout: approve` are refused with 403 unless the minimum allows them (`allowMcpApprove`, `allowOnTimeoutApprove`). Without a minimum nothing changes. See [docs/safe-actions.md](../docs/safe-actions.md#project-minimum).
- A checkpoint fork gets its source session's own policy with the project's current minimum, enforced by the restored session agent; a fork whose restored browser cannot hold what the minimum requires is refused instead of starting on the source's policy.
- A session with a minimum does not start on a session image older than the control plane, which would ignore the minimum; the create fails saying to update the image.
- `openbase up` says how to require holds in every session.
