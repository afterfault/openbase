### Admission and warm pools

- `OPENBASE_MAX_SESSIONS=auto` sizes the Docker host by the memory a session is
  expected to use, `OPENBASE_SESSION_WORKING_SET` (default `512m`, never more
  than `OPENBASE_SESSION_MEMORY`), instead of the per-session limit: an 8 GiB,
  8-CPU host admits 14 sessions instead of 3. A memory guard comes with it:
  while the host's available memory is under `OPENBASE_HOST_MEMORY_FLOOR`
  (default: the larger of 10% of its memory and 512 MiB), creates are answered
  `429` with `Retry-After` and warm-pool refills pause; running sessions are
  not touched. Where the control plane cannot read the session host's memory
  (a Docker daemon on another machine), it says so at start and sizes by the
  limit as before. Explicit values are unchanged.
- With per-session networks, `auto` is also bounded by the networks the Docker
  daemon's address pools can still allocate, less each warm pool's `max`. The
  start log line `session admission` names the rule that bound the result
  (`memory`, `cpu` or `networks`). A create that finds the address pools full
  while sessions that just ended are still removing their networks waits for
  them, up to 15 s.
- A create a warm pool serves no longer waits for or holds a start slot
  (`OPENBASE_MAX_STARTING`): with the slots held by cold starts, a claim from a
  pool with a ready browser is admitted at once.
- `OPENBASE_WARM_POOL_SIZE=0` is no pool: no create takes a warm browser, and
  browsers left from an earlier configuration are removed at start. At start
  the control plane also removes the browsers of pools no longer listed in
  `OPENBASE_WARM_POOLS` and those above what a pool keeps ready now, before
  the first create. Before, they stayed claimable until the leader removed them
  one at a time (about 11 s for 20 browsers), so a pool made smaller looked like
  it had grown past its size after a burst.
