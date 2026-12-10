### Session firewall

- With `OPENBASE_SESSION_FIREWALL=on` (the default), the in-sandbox firewall
  now refuses UDP and TCP port 53 from a session's own processes to a resolver
  of their choice, in both its iptables and nftables forms. Names keep
  resolving through Docker's embedded resolver.
- Port 53 inside `OPENBASE_EGRESS_ALLOW` ranges stays open, so an internal
  resolver opened there is still reachable.
- On Docker's default bridge network, which has no embedded resolver, the
  resolvers in the sandbox's `/etc/resolv.conf` (the first three IPv4 ones)
  are reachable on port 53 and on no other port. A private resolver there no
  longer needs `OPENBASE_EGRESS_ALLOW` for names to resolve.
- DNS over HTTPS, over TLS (port 853) or on another port is ordinary public
  traffic and is not refused.
