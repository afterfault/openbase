### Firecracker runtime (experimental)

- `OPENBASE_RUNTIME=firecracker` runs each session in a Firecracker microVM restored from a memory snapshot of a running browser. It is off unless `OPENBASE_FIRECRACKER_EXPERIMENTAL=true`, needs a Linux host with KVM, and is not isolated for untrusted users: there is no jailer, so Firecracker runs as root. See docs/runtimes/firecracker.md.
- The control plane refuses the runtime with `OPENBASE_EGRESS_ALLOW` or warm pools set.
- Each clone's agent is claimed over vsock before its network device joins the bridge, as an isolated port. A crashed microVM gives up its network device at once, and on start the control plane removes processes and devices a crashed predecessor left.
- `ip` joins the fixed list of system tools the control plane may run.
