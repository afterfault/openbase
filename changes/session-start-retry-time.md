### Sessions

- A session whose browser misses its start time is retried with twice as long, up to `OPENBASE_SESSION_START_TIMEOUT_MAX`, instead of the same time again. On a host that starts browsers a little slower than `OPENBASE_SESSION_START_TIMEOUT`, creates now succeed on the retry instead of failing every attempt.
- A create that fails because the browser did not start, for a reason a busy host explains, says that creating the session again is safe and which settings help (`OPENBASE_SESSION_START_TIMEOUT`, `OPENBASE_WARM_POOL_SIZE`).
