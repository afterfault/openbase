### Production gate

- Fast admission: `OPENBASE_MAX_SESSIONS` and the new `OPENBASE_MAX_STARTING`
  default to `auto`, caps derived from the Docker host's CPUs and memory
  (`50` and `10` in the Helm chart and the operator). A create over either is
  answered `429` at once, with `Retry-After` and a message that says what is
  full and how long to wait, e.g. `capacity: 4 starting, retry in 5 s`.
- The compose file and `openbase up` keep two browsers ready
  (`OPENBASE_WARM_POOL_SIZE=2`; `0` turns the pool off), and the shorthand
  pool grows with demand up to four times its size. Refills run alongside
  cold starts up to the pool's size.
- A sandbox that fails to start is retried once with a fresh one, and a start
  failure names its cause: a docker create or start timeout, out of memory,
  an exhausted address pool or ports, a missing image, or a session that ended
  before its browser started.
- A container whose create timed out is removed, with its function volume
  and its session network, instead of staying behind in the Created state.
- MCP session state (client, API key and owner label, the sessions it
  started or chose to use, current session, eval run) is kept in Postgres, so
  any replica serves an MCP client's next request and a client carries on when
  its replica dies. `DELETE /mcp` ends the MCP session and its run; `GET /mcp`
  answers `405`.
- [docs/slo.md](../docs/slo.md) states the service level objectives, how each
  is measured, and the nightly gate that checks them before a release.
- Chromium 156.0.8078.114 in the browser image.
