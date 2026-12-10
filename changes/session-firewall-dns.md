### Session firewall

- With `OPENBASE_SESSION_FIREWALL=on` (the default), the in-sandbox firewall
  now refuses UDP and TCP port 53 queries from session processes to public
  resolvers, in both its iptables and nftables forms. Names keep resolving
  through Docker's embedded resolver (or, on Docker's default bridge network
  where there is no embedded resolver, the non-loopback resolvers in the
  sandbox's `/etc/resolv.conf`).
- Port 53 inside `OPENBASE_EGRESS_ALLOW` ranges stays open, so operators who
  expose an internal resolver there keep reaching it.
- DNS over HTTPS, over TLS (port 853) or on another port is ordinary public
  traffic and is not refused.
