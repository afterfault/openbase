### Admission and warm pools

- `OPENBASE_MAX_SESSIONS=auto` on the Docker runtime sizes the host by the
  memory a session is expected to use, `OPENBASE_SESSION_WORKING_SET` (default
  `768m`, about a session on a heavy page, never more than
  `OPENBASE_SESSION_MEMORY`), instead of the per-session limit: an 8 GiB, 8-CPU
  host admits 9 sessions instead of 3. A memory guard comes with it: a create
  is admitted only while the host's available memory, less the working set of
  the create and of each start the host does not show yet (sessions admitted
  and not running, sessions started in the last 30 s, warm browsers starting),
  stays at or above `OPENBASE_HOST_MEMORY_FLOOR` (default: the larger of 10% of
  its memory and 512 MiB); otherwise it is answered `429` with `Retry-After`.
  Warm-pool refills obey the same rule, and a cold start does not begin while
  the host is under the floor. The guard stops new starts when the host is
  low; it cannot stop running sessions from growing, so a host whose sessions
  each use more than the working set should raise
  `OPENBASE_SESSION_WORKING_SET` or set `OPENBASE_MAX_SESSIONS`. Where the
  control plane cannot read the session host's memory (a Docker daemon not on
  a local socket, or on another machine), and with any other runtime, auto
  sizes by the limit as before; with Docker the log says so at start. Explicit
  values are unchanged.
- With per-session networks, `auto` is also bounded by the networks the Docker
  daemon's address pools can still allocate, less each warm pool's `size`
  (a pool of 2 on a stock daemon beside the compose stack leaves 25). A pool
  grows past its size only while a session network is free; a refill that
  finds none is skipped and tried again later, logged once per pause. The start
  log line `session admission` names the rule that bound the result (`memory`,
  `cpu` or `networks`). A create that finds the address pools full while
  sessions that just ended are still removing their networks waits for them,
  up to 15 s.
- A create a warm pool serves no longer waits for or holds a start slot
  (`OPENBASE_MAX_STARTING`): with the slots held by cold starts, a create the
  cap refuses is admitted for a pool whose settings match it while that pool
  has more ready browsers than creates already admitted for it this way. Every
  other create over the cap is refused at once, as before. If the pool's
  browser goes to another create after all, the create waits up to 5 s for a
  start slot and is then refused with `429` and `Retry-After`. Every cold
  start, including the retry of a session whose warm browser failed to start,
  holds a start slot.
- Upgrading: drain the replicas before the new version starts. A replica of
  an older version that adopts a session admitted for a warm pool would start
  it without a start slot.
- `OPENBASE_WARM_POOL_SIZE=0` is no pool: no create takes a warm browser, and
  browsers left from an earlier configuration are removed at start, including
  ones still starting or half claimed, which a cleanup-only pool manager
  removes until none are left. At start
  the control plane also removes the browsers of pools no longer listed in
  `OPENBASE_WARM_POOLS` and those above what a pool keeps ready now, before
  the first create. Before, they stayed claimable until the leader removed them
  one at a time (about 11 s for 20 browsers), so a pool made smaller looked like
  it had grown past its size after a burst.
