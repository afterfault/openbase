### Tab ownership

- A session's tabs can be owned: by a person (`human`) or an agent or CDP client (`agent:<name>`). The CDP gateway, the MCP tools and the live view let only a tab's owner drive it; a private tab refuses other agents' reads too. A session with no owned tabs works as before. See [tab ownership](../docs/tab-ownership.md).
- `GET /v1/x/sessions/{id}/tabs`, `POST /v1/x/sessions/{id}/tabs/{pageId}/owner` (with compare-and-set `expect`) and `GET /v1/x/sessions/{id}/tabs/log`, the same under `/live/{id}/tabs` for a person's control link, and the MCP `tabs` actions `claim`, `release` and `give`. Every change is logged and published as a `tab.owner` event.
- Popups follow the tab that opened them, unless opened with `noopener`. A tab linked by an opener to a tab another principal owns, in either direction, is not driven (`tab_linked`); the live view and MCP `tabs claim` follow the same links.
- Frames and workers named by their own target id, and service and shared workers, belong to no tab: acting commands to them are refused (`tab_owner_unknown_target`). Pausing another's tab's new targets (`waitForDebuggerOnStart`) is acting on it, and a browser-wide `Tracing.start` is refused while another principal has a private tab.
- A person can point at an element in the live view and send it to the agents with a note: `POST /live/{id}/annotations`, the `annotation.created` event, the MCP `annotations` tool and `GET /v1/x/sessions/{id}/annotations`.
- A compiled function run on a session with owned tabs is refused (`tab_owned`).
