# Firecracker spike

Tools behind [docs/runtimes/firecracker.md](../../docs/runtimes/firecracker.md): a guest init, a test app,
and `fcspike`, which boots a base microVM, snapshots it and measures restores, live
forks and hibernation. Everything runs as root on a Linux host with `/dev/kvm`.

- `build-rootfs.sh WORK IMAGE` exports the browser image into an ext4 root filesystem
  with `fcinit` as PID 1 (starts the agent warm, answers identity calls on vsock port
  52) and `fcapp` (a login SPA with a WebSocket and a TLS endpoint, used by the fork
  checks). It also creates a test CA; trust it in the guest with a Chromium managed
  policy (`CACertificates`) if you want the TLS checks to resume sessions.
- `net.sh up N` creates bridge `fcbr0` (10.210.0.1/16) and the taps the runs use;
  `net.sh down N` removes them.
- Put `firecracker` in `WORK/bin` and a guest kernel with `CONFIG_VMGENID` in
  `WORK/kernel/vmlinux`.

```sh
fcspike boot -work WORK                                  # 1-vCPU base VM to settled Chromium, eth0 down, snapshot to WORK/snaps/base
fcspike burst -work WORK -n 1 -backend uffd -record WORK/snaps/base/ws.json   # record the restore working set
fcspike burst -work WORK -n 10 -backend file             # N clones at once: restore to CDP-ready, CPU, PSS, identity
fcspike burst -work WORK -n 10 -backend uffd             # auto-loads WORK/snaps/base/ws.json for fault-order prefetch
fcspike burst -work WORK -n 10 -backend file -use        # then open the app in a new context per clone, measure again
fcspike fork -work WORK -n 10                            # live-snapshot a logged-in session, restore 10 forks, check state
fcspike hibernate -work WORK -reps 5                     # hibernate to disk and wake, warm and cold page cache
```

By default `fcspike burst` enables pre-spawned Firecracker processes (`-prespawn`),
direct netlink bridge attach and static neighbor priming (`-netlink`), combined
identity+claim in one vsock call (`-combined`), and fault-order prefetch
(`-prefetch-mode fault-order`) using `WORK/snaps/<snap>/ws.json` when present.
Pass `-prespawn=false -netlink=false -combined=false` to compare against the
earlier baseline path.

Each run writes a JSON file under `WORK/results` with per-clone phases (spawn, snapshot
loaded, identity call, tap attached, claim, CDP ready), Firecracker CPU time split into
guest and host-kernel time, the cgroup's CPU counters, smaps totals and the host load
before and after. Run it inside a capped scope on shared hosts, for example
`systemd-run --scope -p CPUQuota=400% -p MemoryMax=12G fcspike ...`, and give busy hosts
a longer `-guest-timeout`.
