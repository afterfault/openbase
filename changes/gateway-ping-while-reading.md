### CDP gateway

- A client sending a CDP message of up to 32 MiB is seen as active while the
  message arrives, not only when it is complete, so a slow upload is no longer
  disconnected with `client_closed` for a missed ping.
