### Session firewall

- The in-sandbox firewall (`OPENBASE_SESSION_FIREWALL=on`, the default) now
  loads on kernels built without the iptables owner match
  (`CONFIG_NETFILTER_XT_MATCH_OWNER`), such as many microVM guest kernels:
  there it loads the same rules as a native nftables ruleset. Sessions on
  such hosts used to fail to start with "Extension owner is not supported".
  The browser images now include `nft`.
- The firewall refuses DNS queries that do not go through Docker's resolver,
  public resolvers included.
- When neither form of the firewall loads, the error names the kernel
  options each one needs.
