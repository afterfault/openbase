### CDP gateway

- A client sending a large CDP message (tens of MiB) on a slow or busy link
  is no longer disconnected with `client_closed` when it misses a ping
  while still sending.
