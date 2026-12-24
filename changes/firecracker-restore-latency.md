### Firecracker

- Faster Firecracker snapshot restores: `OPENBASE_FIRECRACKER_PREWARM` (default `2`) pre-spawns Firecracker processes and tap devices ready for restore, and `OPENBASE_FIRECRACKER_MEMORY=auto` uses `uffd` with pre-compiled fault-order working-set prefetch when `ws.json` exists next to the snapshot. The default stays `file`, which loads the first page sooner.
- Combined guest identity and claim into a single vsock round trip (falling back cleanly to two calls for older snapshots), replaced `ip` subprocesses with direct netlink tap attach and static ARP/FDB neighbor priming, and kept a pre-dialed browser CDP WebSocket warm in `openbase-agent` across snapshots. The agent does this in every runtime, and gives a client a fresh connection when the idle one has died.
