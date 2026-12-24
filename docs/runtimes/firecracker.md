# Firecracker runtime (experimental)

`OPENBASE_RUNTIME=firecracker` runs each session in its own [Firecracker](https://firecracker-microvm.github.io)
microVM, restored from a memory snapshot of a VM whose Chromium and agent were
already running. There is no warm pool: a session starts from the snapshot, so
the browser does not boot. A running session can be checkpointed and forked, and
a fork keeps its pages, JavaScript heap, cookies, storage and the WebSockets it
holds to servers inside the VM.

It is a spike, not a supported runtime, and it is **not isolated for untrusted
users**: there is no jailer, so every Firecracker process runs as root next to the
control plane (see [Security and isolation](#security-and-isolation)). It needs a
Linux host with KVM, it is off unless `OPENBASE_FIRECRACKER_EXPERIMENTAL=true`, and it
supports only sessions whose settings match the snapshot (see [Limits](#limits)). The measurements below
come from a busy, nested-virtualised host and are far from what the design is
for; read [the numbers](#measurements) with that in mind.

## How it works

- **One base snapshot per launch configuration.** `bench/firecracker` builds a root
  filesystem from the browser image (`images/browser/Dockerfile`), boots it with a
  small init (`fcinit`) that starts the agent warm, waits until Chromium answers
  and settles, brings `eth0` down (so restore does not pay `synchronize_rcu()` to
  reconfigure it), and takes a full snapshot: `vm.snap` (device state, 20 KiB) and
  `mem.snap` (guest memory, 1 GiB for the default 1 vCPU, 1 GiB VM). The warm agent
  keeps one pre-dialed idle WebSocket to Chromium's browser endpoint across the
  snapshot so the first `/cdp` client skips the local WebSocket handshake.
  `base.json` next to the snapshot records the warm agent's pool token, the
  control-plane URL it calls back to and its launch settings.
- **Start = restore + claim.** A small prewarm pool (`OPENBASE_FIRECRACKER_PREWARM`,
  default 2) keeps Firecracker processes and tap devices ready with their API
  sockets open. `Start` takes a prewarmed process (or spawns one if the pool is
  empty), loads the snapshot with the tap and vsock overridden, and sends a single
  combined identity-and-claim call over vsock. Inside the guest, `fcinit` sets the
  wall clock from the host, claims the warm agent over a pre-opened loopback
  connection (before bringing `eth0` up, so Chromium's network watcher does not
  wake during claim), and configures the new MAC, IPv4 address, route and static
  gateway ARP entry; the kernel reseeds its RNG from the VM generation ID that
  changes on every restore. From then on the agent refuses the snapshot's pool
  token (older snapshots that do not handle the combined call fall back to a
  second vsock claim call). Only then does the driver attach the tap to the bridge
  via netlink as an isolated port and install static neighbor/FDB entries, so two
  clones never answer for the same address, no clone on the network still accepts
  the shared pool token, and the first TCP handshake does not wait on ARP.
- **Guest memory** comes from the snapshot file in one of three modes (`OPENBASE_FIRECRACKER_MEMORY`):
  - `file` (default): Firecracker maps `mem.snap` privately. Pages a clone only reads stay
    in the host page cache, shared by every clone; a clone pays only for the pages
    it writes.
  - `uffd`: memory is anonymous and filled on fault by a userfaultfd page
    server in the control plane. If the snapshot directory has a `ws.json`
    (the pages a restore touched, recorded with `fcspike burst -record`), the
    driver compiles the prefetch plan once at startup (deduplicating and
    pre-classifying zero pages) and streams it in fault order as soon as the
    UFFD session connects, concurrently with the guest. Each clone owns every
    page it touched, trading memory sharing for lower latency and fewer faults.
  - `auto`: `uffd` with prefetch when the snapshot directory contains a
    `ws.json`, and `file` otherwise.

  `uffd` can answer the first CDP command a little sooner, but everything the recorded
  working set doesn't cover is then faulted in one page at a time. A session
  that goes on to load a page is slower for it ([First page](#first-page)), and
  a full checkpoint of a `uffd` source takes several times as long.
- **Pause, checkpoint, fork.** Pause and resume map to Firecracker's VM state.
  A checkpoint is live: the driver pauses the VM's vCPUs, Firecracker writes a
  snapshot under `OPENBASE_FIRECRACKER_CHECKPOINT_DIR` (kept for
  `OPENBASE_FIRECRACKER_CHECKPOINT_TTL`, default 1 h), and the VM resumes with
  the same session, address and client connections. By default the snapshot
  is a diff, and the driver completes it after the VM resumes
  ([Source pause](#source-pause)). Restoring the checkpoint
  gives a new microVM with its own slot and identity, holding the source's
  agent; the session layer rebinds it to the new session's token, after which
  it refuses the source's.
- **Disk.** The root filesystem is attached read-only and shared by every
  microVM; everything the browser writes (profile, cookies, storage, caches,
  downloads) is on tmpfs inside the guest, so it is part of guest memory. A
  clone's writable state therefore always matches its memory snapshot and is
  copy-on-write through the private mapping of the memory file; there is no
  per-clone disk to copy. See [Disk for clones](#disk-for-clones).
- **Lifecycle.** Firecracker processes are children of the control plane and
  end with it; a dead microVM is reported through `Watch` and ends its session.
  Taps are named `obfct<slot>`. A microVM that exits by itself gives up its tap and
  bridge port at once; its directory goes when the session layer removes it. On
  start the control plane kills Firecracker processes left under
  `OPENBASE_FIRECRACKER_DIR` by a crashed predecessor and deletes every `obfct*` tap,
  so run one control plane per host.

## Setup

Host requirements:

- Linux on x86_64 with `/dev/kvm` readable and writable by the control plane.
  Bare metal, or an instance type with hardware virtualisation exposed to the
  guest (nested virtualisation works but is slow, see below).
- Firecracker 1.18 or newer at `OPENBASE_FIRECRACKER_BINARY`, and a guest kernel
  with `CONFIG_VMGENID` (the Firecracker CI 6.1 kernels have it). Without the
  VM generation ID clones share the kernel RNG state until it reseeds by itself.
- A Linux bridge (`OPENBASE_FIRECRACKER_BRIDGE`, default `obfc0`; the name must not
  start with `obfct`) holding the first host address of `OPENBASE_FIRECRACKER_SUBNET`
  (default `10.210.0.0/16`), with forwarding and NAT for whatever the sessions may
  reach, and no forwarding from the bridge back to itself, so clones cannot reach
  each other through the host (for example `iptables -I FORWARD -i obfc0 -o obfc0 -j DROP`).
  The control plane must listen on the address in `base.json` for agent callbacks.
- The control plane runs as root (it creates tap devices and `/dev/kvm` VMs).
- A short `OPENBASE_FIRECRACKER_DIR`. Each microVM's API, vsock and page-server
  sockets live in `OPENBASE_FIRECRACKER_DIR/vms/<id>/`, and a Unix socket path
  is limited to 108 bytes, including its ending NUL. The longest one is 34 bytes
  longer than the directory, so the directory may be at most 73 bytes; the
  control plane refuses to start with a longer one and names it. Keep it near
  the root of a filesystem (the default, `/var/lib/openbase/firecracker`, is
  fine), and give the driver tests a short `TMPDIR` too.

Build a base snapshot and point OpenBase at it:

```sh
sudo bench/firecracker/build-rootfs.sh /var/lib/fcspike openbase/browser:main
sudo bench/firecracker/net.sh up 100
sudo /var/lib/fcspike/bin/fcspike boot -work /var/lib/fcspike   # writes snaps/base/{vm.snap,mem.snap,base.json}

export OPENBASE_RUNTIME=firecracker OPENBASE_FIRECRACKER_EXPERIMENTAL=true
export OPENBASE_FIRECRACKER_SNAPSHOT=/var/lib/fcspike/snaps/base OPENBASE_FIRECRACKER_BRIDGE=fcbr0
```

The spike's snapshot runs a headless 1280x720 browser, which no default session
matches. For sessions the control plane starts, give `build-rootfs.sh` and
`fcspike boot` the launch settings a warm-pool browser of that control plane
would get, as JSON in `FCSPIKE_LAUNCH`: the default viewport, its self-connect URL
(`OPENBASE_CONNECT_URL`; the claim replaces the placeholder key digest) and, unless
egress is disabled, an empty egress block:

```sh
export FCSPIKE_LAUNCH='{"viewport":{"width":1280,"height":800},"egress":{},
  "selfConnect":{"connectUrl":"wss://openbase.example.com","signingKeySha256":"0000000000000000000000000000000000000000000000000000000000000000"}}'
```

| Setting | Default | Meaning |
| --- | --- | --- |
| `OPENBASE_FIRECRACKER_EXPERIMENTAL` | unset | must be `true` |
| `OPENBASE_FIRECRACKER_SNAPSHOT` | required | directory with `vm.snap`, `mem.snap`, `base.json` (and optionally `ws.json`) |
| `OPENBASE_FIRECRACKER_BINARY` | `/usr/local/bin/firecracker` | the Firecracker executable |
| `OPENBASE_FIRECRACKER_DIR` | `/var/lib/openbase/firecracker` | per-VM sockets and logs, checkpoints |
| `OPENBASE_FIRECRACKER_BRIDGE` | `obfc0` | bridge the taps join |
| `OPENBASE_FIRECRACKER_SUBNET` | `10.210.0.0/16` | IPv4, /29 or wider; first host is the bridge |
| `OPENBASE_FIRECRACKER_MEMORY` | `file` | `file`, `uffd`, or `auto` (`uffd` with prefetch when `ws.json` exists, else `file`). `uffd` can answer the first CDP command a little sooner but loads the first page more slowly and shares no memory between clones |
| `OPENBASE_FIRECRACKER_PREWARM` | `2` | pre-spawned Firecracker processes and taps ready for restore (`0`-`64`; `0` disables) |
| `OPENBASE_FIRECRACKER_CHECKPOINT_TTL` | `1h` | how long a checkpoint is kept |
| `OPENBASE_FIRECRACKER_CHECKPOINT_DIR` | `OPENBASE_FIRECRACKER_DIR/checkpoints` | where checkpoints are written; each takes as much room as guest memory. A tmpfs directory also works. Expired checkpoints are deleted there; other files are left alone |
| `OPENBASE_FIRECRACKER_CHECKPOINTS` | `diff` | `diff`: write only the pages the guest changed while the source is paused. `full`: write all guest memory then, with no dirty page tracking |

The driver test against a real snapshot (start, claim, pause, resume,
checkpoint, two forks, remove, for both memory backends):

```sh
sudo OPENBASE_FIRECRACKER_TEST_SNAPSHOT=/var/lib/fcspike/snaps/base \
  OPENBASE_FIRECRACKER_TEST_BINARY=/var/lib/fcspike/bin/firecracker OPENBASE_FIRECRACKER_TEST_BRIDGE=fcbr0 \
  go test -tags integration -run TestDriverOnKVM ./internal/runtime/firecracker/
```

## Limits

The driver refuses (`ErrUnsupported`) a session the snapshot cannot become:

- settings that differ from the snapshot's (viewport, headless, extensions,
  proxy and the rest of what `contract.WarmBypass` checks), including session CA
  certificates, which need a fresh browser;
- a control-plane URL other than the one in `base.json`;
- function volumes.

The control plane also refuses to start with the runtime when
`OPENBASE_EGRESS_ALLOW` or warm pools are set: the taps have no egress
filtering yet, and every start is already a restore. A control-plane restart
ends every microVM, and checkpoints are kept on the host that took them.

## Checkpoint and fork

The [checkpoint and fork API](modal.md#experimental-checkpoint-and-fork) works on this
runtime, with one difference: a checkpoint does not end its session.

- `POST /v1/sessions/{id}/fork` with `{"count": N}` (1 to 50) takes a live
  checkpoint of the running session and starts N forks of it. The source is
  paused only while its snapshot is written, then goes on with its clients
  connected. Each fork is a copy of the whole machine: its tabs, page state,
  JavaScript heap, cookies, `localStorage`, `sessionStorage`, IndexedDB and
  connections inside the VM. The checkpoint is deleted once the forks started.
  `stream` works as on Docker ([Live fork](../live-fork.md)), with every line at
  once; `waitSec` and `carry` have no effect and forks have no `carried` report.
- `POST /v1/x/sessions/{id}/checkpoint` answers `sourceEnded: false`; the
  checkpoint can be forked (`POST /v1/x/checkpoints/{id}/fork`) until
  `OPENBASE_FIRECRACKER_CHECKPOINT_TTL` (its `expiresAt`), and
  `DELETE /v1/x/checkpoints/{id}` frees its files at once.
- Forks count against the project's concurrent sessions like any session.
  The same sessions are refused as on Modal: recorded, function, context-saving
  and proxied sessions.
- A session in [safe-action mode](../safe-actions.md) cannot be checkpointed or
  forked while it holds requests awaiting a decision: the call answers `409`
  naming them, and they stay pending. Decide them, then fork. While the
  snapshot is written, new holds are refused.
- A checkpoint's files stay on the host of the server replica that took it,
  and only that replica can fork it. With several replicas, a fork request
  that reaches another one answers `409` (the checkpoint is held by another
  server replica), and deleting the checkpoint there removes its record while
  its files go at the end of `OPENBASE_FIRECRACKER_CHECKPOINT_TTL`. A live fork
  (`POST /v1/sessions/{id}/fork`) takes its checkpoint and forks it in one
  request, on the replica that runs the session; like any checkpoint, it is
  refused with `409` when it reaches another replica.
- The source is paused only while Firecracker writes the pages the guest
  changed since its last snapshot or restore ([Source pause](#source-pause)).
  The finished checkpoint holds all of guest memory (1 GiB for the default
  VM). Forks map that file privately, so they share the pages they only read.

The driver test for live fork signs in to the guest's test app in a session,
forks it five times and checks that every fork has the cookie and
`localStorage`, that a change in one fork reaches neither the others nor the
source, that forks cannot reach each other, and that the source still
answers CDP. `TestLiveForkBench` measures the pause and the forks for the
counts in `OPENBASE_FIRECRACKER_TEST_FORKS`:

```sh
sudo OPENBASE_FIRECRACKER_TEST_SNAPSHOT=/var/lib/fcspike/snaps/base \
  OPENBASE_FIRECRACKER_TEST_BINARY=/var/lib/fcspike/bin/firecracker OPENBASE_FIRECRACKER_TEST_BRIDGE=fcbr0 \
  OPENBASE_FIRECRACKER_TEST_FORKS=1,10,50 \
  go test -tags integration -run 'TestLiveFork' -v -timeout 30m ./internal/runtime/firecracker/
```

The KVM tests write checkpoints, 1 GiB each, under
`OPENBASE_FIRECRACKER_TEST_CHECKPOINT_DIR`, or the test's temporary directory
if that is unset. `OPENBASE_FIRECRACKER_TEST_CHECKPOINTS` picks `diff` (the
default), `full`, or `full-sync`: full and synced, as checkpoints were
before. `TestDiffCheckpointMatchesGuestMemoryOnKVM` (see [Source
pause](#source-pause)) needs room for two checkpoints there.

### Source pause

A checkpoint must be the guest exactly as it was when its vCPUs stopped. A
full snapshot gets that by writing all of guest memory while they are
stopped. With `OPENBASE_FIRECRACKER_CHECKPOINTS=diff` (the default), the stop
covers only what changed:

- Every microVM is loaded with KVM's dirty page log on
  (`track_dirty_pages`). The driver keeps open the memory file the guest's
  memory equals apart from the logged pages: first the snapshot it was
  restored from, then its own last checkpoint. That file is never written
  again, and holding it open keeps it readable after its checkpoint is
  deleted.
- At a checkpoint, Firecracker writes a diff snapshot: the device state, and
  a memory file as long as guest memory holding only the pages the guest (or
  a device emulating for it) wrote since the last snapshot, with a hole for
  every other page. Then the vCPUs resume.
- While the guest runs, the driver fills each hole from the same range of
  the kept file. Those pages were unchanged when the vCPUs stopped, and the
  kept file never changes, so the finished file is the guest's memory at that
  moment. Only then does the checkpoint ID go back to the caller, so no fork
  can start from a half-finished file.
- If a snapshot fails, Firecracker 1.18 may already have marked pages clean
  that it never wrote. So the driver forgets the kept file, and the VM's next
  checkpoint is a full one, which starts a new chain.
- Holes must mean "not written", page by page. At start the driver writes two
  pages, one of them zeros, into a sparse file in the checkpoint directory,
  and checks that exactly those pages read back as data. A tmpfs with huge
  pages (one written page becomes 2 MiB of data) or a filesystem that stores
  zero blocks as holes fails this check, and the control plane refuses to
  start, naming the directory. Choose another directory, or set
  `OPENBASE_FIRECRACKER_CHECKPOINTS=full`.
- Checkpoint files are not synced to disk, in either mode. Firecracker's
  fsync of 1 GiB was most of the old pause (about 2.9 s against 0.7-0.9 s
  without it, below). Skipping it is safe because a checkpoint never outlives
  the host that wrote it:
  - it serves forks on this host only;
  - the microVMs it could be forked from end with the control plane;
  - a host crash is the only thing that loses unsynced data.
  Each checkpoint records the host's boot ID, and a fork of a checkpoint
  written before the host restarted is refused rather than restored from a
  file that may be incomplete.
- Before it pauses the source, a checkpoint checks that its directory has room
  for all of guest memory, and fails with the free and needed sizes if not.
  Concurrent checkpoints each check on their own.

`TestDiffCheckpointMatchesGuestMemoryOnKVM` runs three checkpoints in a row
on a working browser, for both memory backends. It completes each diff and
compares it byte for byte with the guest's memory, read from the Firecracker
process while the vCPUs are still stopped. A second snapshot can't be the
reference, because creating a snapshot writes guest memory itself: the vsock
device queues a transport reset event, one page.

Trade-offs:

- **Dirty page tracking is on for every microVM** when checkpoints are
  `diff`. KVM then takes a fault on the guest's first write to each page
  after a snapshot, and maps guest memory in 4 KiB pages. On the test host,
  start and fork times with tracking on fell inside the range of earlier runs
  without it. That was not a controlled comparison ([Checkpoint pause by
  mode](#checkpoint-pause-by-mode)). A host that never
  checkpoints can set `OPENBASE_FIRECRACKER_CHECKPOINTS=full` to turn
  tracking off.
- **The pause no longer depends on guest memory size**, but the checkpoint
  call still writes all of it. Filling the holes takes 0.6-1.4 s after the
  source resumes, so the call returns sooner than a synced full snapshot did
  (1.2-1.6 s against about 2.9 s on disk), and the source runs meanwhile.
- **Checkpoint directory.** The default, `OPENBASE_FIRECRACKER_DIR/checkpoints`,
  is on disk. A tmpfs directory (for example one under `/dev/shm`) cut the
  measured pause further, from about 90-160 ms to 50-75 ms. Each checkpoint
  then holds guest memory in RAM until it is deleted or expires
  (`OPENBASE_FIRECRACKER_CHECKPOINT_TTL`). A tmpfs's free space is its size
  limit, not free RAM, so size the mount below the RAM the host can spare.
  The room check counts free space only.
- **One open memory file per checkpointed microVM.** The driver keeps the
  file the next diff is completed from. A checkpoint deleted while its source
  still runs keeps its disk space, or its RAM on tmpfs, until the source's
  next checkpoint or its end.

### Disk for clones

A writable block device would have to be copied per clone at exactly the
moment of the snapshot, and on ext4 there are no reflinks. The options were:

- a sparse copy of the image per clone: simple, but it reads and writes the
  whole used part of the image for every clone, on the fork's critical path;
- an overlay filesystem: not possible for a block device the guest mounts
  itself (Firecracker has no shared filesystem device);
- a device-mapper snapshot (or thin snapshot) per clone over a read-only
  origin: constant-time to create, copy-on-write per clone, but it needs loop
  devices and device-mapper tables per VM and a way to freeze the source's
  disk at the snapshot.

None is needed today: the root filesystem is read-only and every write the
guest makes lands in tmpfs, which the memory snapshot already holds and the
private mapping already makes copy-on-write. A writable workspace disk (see
[Co-located workspace](#co-located-workspace-design)) would use a
device-mapper snapshot per clone, the only option that is copy-on-write and
constant-time on ext4.

## Security and isolation

Run this runtime only for trusted users on a host that serves nothing else.

- **No jailer.** Firecracker runs as root, as a child of the control plane, with
  no chroot, cgroup or seccomp set by OpenBase beyond Firecracker's own filters.
  A guest that escapes Firecracker owns the host. The control plane says so when
  it starts, and refuses the runtime unless `OPENBASE_FIRECRACKER_EXPERIMENTAL=true`.
- **Clones and the pool token.** Every clone starts as the snapshot's warm agent,
  with the pool token in `base.json`. The claim goes over vsock before the tap is
  on the bridge, so by the time a clone is reachable over the network its agent
  accepts only its own session token.
- **Clones and each other.** Taps are isolated bridge ports: the bridge forwards
  their traffic only to the host, never to another tap. Traffic routed back
  through the host must be dropped by the host firewall (see [Setup](#setup)).
  A guest can reach every service the host offers on the bridge address.
- **Randomness.** The kernel RNG is reseeded on every restore through the VM
  generation ID (verified: clones of one snapshot read different `getrandom`
  values). `Math.random` and TLS session tickets are still the same in every
  clone ([What a clone shares](#what-a-clone-shares-with-its-source)).
- **No egress filtering.** The control plane refuses to start with
  `OPENBASE_EGRESS_ALLOW` or warm pools set, rather than run sessions without the
  filtering those promise.

## Measurements

All numbers come from one shared cloud VM with 8 vCPUs and 62 GiB, the same
kind of host as [benchmarks.md](../benchmarks.md). The host is itself a KVM
guest, so the microVMs ran under nested virtualisation. Firecracker 1.18.0,
a 6.1 guest kernel, 1 GiB RAM per microVM, and Chromium from `openbase/browser`
in headless mode. Restore to CDP ready runs from the moment the harness starts
a restore to the first `Browser.getVersion` reply through the claimed agent.
Reproduce with [bench/firecracker](../../bench/firecracker/README.md).

Because other workloads on the shared host move its load average between 5 and
300, every table records the host 1-minute load average and how many cores the
`systemd-run --scope` cgroup actually received during the run (`CPUQuota=300%`,
`MemoryMax=12G` for the before/after runs; `CPUQuota=400%` for the earlier
high-load spike runs).

### One session

Product path (`Driver.Start` with `Prewarm=2` -> first `Browser.getVersion` CDP
reply, 5 warm-cache runs after 1 warm-up via `TestStartCDPLatencyOnKVM`,
`CPUQuota=300%`):

| Path | Memory | vCPUs | Load (1m) | `Start` (p50 / max) | First CDP reply (range / p50) | Demand faults (p50) |
| --- | --- | --- | --- | --- | --- | --- |
| **Driver (`TestStartCDPLatencyOnKVM`)** | **`auto` (`uffd` + prefetch)** | **1** | **11.8-12.5** | **148 / 292 ms** | **224-363 ms (p50 260 ms)** | **184 / 10,031** |
| **Driver (`TestStartCDPLatencyOnKVM`)** | **`file`** | **1** | **11.8** | **215 / 246 ms** | **275-455 ms (p50 357 ms)** | — |

Harness before/after comparison (`fcspike burst`, 5 runs each with a warm host
page cache on the same host). **Before** is the original 2-vCPU snapshot and
restore path (spawn on demand, `ip` subprocesses, separate `identity` and
`claim`, no warm CDP socket). **After** is the 1-vCPU settled snapshot with
`eth0` down at snapshot time, pre-spawned Firecracker processes and taps,
netlink + forwarding-readiness wait + static ARP/FDB, combined identity+claim
before `eth0` up, pre-dialed CDP browser WebSocket, and pre-compiled
fault-order prefetch.

| Run | Memory | vCPUs | Load (1m) | Cores got | Restore to CDP ready (range / p50) | Snapshot loaded (p50) | Identity + claim (p50) | Firecracker CPU (p50) | RSS at ready (p50) |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Earlier spike (heavy load) | file | 2 | 40-300 | 0.3-1.8 | 1.04-2.96 s (p50 2.09 s) | 28-94 ms | — | 740-1040 ms | — |
| Earlier spike (heavy load) | uffd + prefetch | 2 | 40-300 | 0.3-1.8 | 0.93-1.64 s (3 runs) | 23-163 ms | 739 ms (best) | 350-490 ms | — |
| Before | file | 2 | 11.3-12.3 | 0.99 | 313-450 ms (p50 377 ms) | 23.5 ms | 305.9 ms | 340 ms | 162.8 MiB |
| Before | uffd + prefetch | 2 | 12.3-12.5 | 0.91 | 232-352 ms (p50 301 ms) | 35.6 ms | 267.9 ms | 180 ms | 62.0 MiB |
| Before | file | 2 | 5.4-8.8 | 1.18 | 233-1199 ms (p50 262 ms) | 18.0 ms | 210.2 ms | 320 ms | 85.9 MiB |
| Before | uffd + prefetch | 2 | 5.4-8.8 | 1.15 | 169-1164 ms (p50 198 ms) | 20.7 ms | 167.1 ms | 170 ms | 61.7 MiB |
| **After** | **uffd + prefetch (`auto`)** | **1** | **7.7-7.9** | **0.95** | **172-230 ms (p50 199 ms)** | **22.6 ms** | **119.2 ms** | **140 ms** | **42.8 MiB** |
| **After** | **file** | **1** | **7.7-7.9** | **0.84** | **190-286 ms (p50 272 ms)** | **12.1 ms** | **183.9 ms** | **210 ms** | **74.7 MiB** |
| After (moderate load) | uffd + prefetch (`auto`) | 1 | 19.9-22.9 | 0.77 | 226-274 ms (p50 240 ms) | 32.2 ms | 162.8 ms | 150 ms | 29.6 MiB |
| Before vs After (heavy load, 3 runs) | file -> uffd + prefetch | 2 -> 1 | 71.6-86.9 | 0.52 -> 0.67 | 1439 ms -> **415 ms** (p50) | 43.0 -> 46.1 ms | 1245 -> 286 ms | 720 -> 210 ms | 151.7 -> 37.1 MiB |

In the low-load before runs (load 5.4-8.8), 1 of 5 restores in both `file`
(1199 ms) and `uffd + prefetch` (1164 ms) hit a ~1 s ARP/TCP-SYN stall after
attaching the tap, and the 2-vCPU guests consumed 1.15-1.18 cores and 170-320 ms
of CPU. After the changes, 10 of 10 single-session restores (5 `uffd + prefetch`
and 5 `file`) finished under 286 ms with zero stalls, 140 ms Firecracker CPU
in `uffd + prefetch` (only 31-77 demand faults out of 10,031 prefetched pages),
and 210 ms CPU in `file`.

Phase breakdown for the median `uffd + prefetch` restore after the changes
(load 7.7, 0.92 cores): pre-spawned process ready at **0.1 ms**, snapshot loaded
and vCPUs running at **22.6 ms** (p50 across the 5 runs; 32.0 ms on run 4),
combined identity+claim answered over vsock at **116.0 ms** (39.6 ms inside the
guest), tap attached and static neighbor installed via netlink at **119.2 ms**,
first `Browser.getVersion` CDP reply at **198.6 ms**.

### First page

The first CDP reply is not the whole start: a restored browser still has to
fault in the memory it needs to load a page. These runs go through the control
plane, one session at a time, and time from the create request: the first CDP
reply, a small page without network loaded, and a screenshot after a click and
typing. Arms were interleaved on a shared 8-vCPU host with nested
virtualisation. Medians of 10 sessions each at a load of 21 to 53:

| Start | First CDP reply | Page loaded | Screenshot |
| --- | --- | --- | --- |
| Docker, warm pool of 2 | 0.21 s | 0.45 s | 0.96 s |
| Firecracker, `file` | 0.68 s | 2.4 s | 3.1 s |
| Docker, cold | 2.5 s | 2.8 s | 3.5 s |

So for one session a restore answers sooner than a cold container, but gets to
its first screenshot only a little sooner. At a load of 37 to 71 the medians to
the screenshot were 2.2 s, 6.3 s and 11.2 s, and 15.7 s for `uffd` + prefetch.
Alternating only the two memory modes, 18 sessions each, gave 5.8 s with
`file` and 10.7 s with `uffd` + prefetch, with the first CDP reply about the
same (1.23 s and 1.13 s). The recorded working set covers the restore, not a
page load, so `uffd` serves the rest page by page. That is why `file` is the
default.

Ten creates at once, time to the first CDP reply, four bursts each at a load
of 36 to 57:

| Start | p50 | p95 |
| --- | --- | --- |
| Docker, warm pool of 10 | 0.39 s | 0.65 s |
| Firecracker, `file` | 2.2 s | 3.4 s |
| Docker, warm pool of 2 | 7.5 s | 10.7 s |
| Docker, cold | 8.6 s | 15.3 s |

A warm pool that has a ready browser beats a restore, and keeps those browsers
running for it. A restore helps when more sessions start than the pool holds,
and in memory: an idle session took 57-75 MiB (PSS) here, against 199 MiB on
Docker.

### Optimisations tried

Each change was measured on this host; only the ones that helped were kept:

- **Pre-spawned Firecracker processes (`OPENBASE_FIRECRACKER_PREWARM`) — kept:** cut process spawn and API-socket wait from 1.2-18 ms (single) and 13-219 ms (50-clone burst) to 0.0-0.2 ms.
- **Pre-created taps, direct netlink attach, forwarding wait and static ARP/FDB — kept:** replaced `ip` subprocesses (~40-60 ms in the driver, 10-22 ms in the harness) with <4 ms netlink calls, waited via `RTMGRP_LINK` for `IFF_LOWER_UP` + `BR_STATE_FORWARDING` so the first TCP SYN is never dropped by `br_dev_xmit` while `linkwatch` finishes asynchronously (cutting `Driver.Start` -> first CDP reply p50 from 1.297 s to 260 ms), and installed static neighbor/FDB entries (first TCP SYN-ACK dropped from 10-27 ms to 0.6-4.5 ms).
- **Combined identity + claim in one vsock round trip, claimed before `eth0` up over a warm loopback socket — kept:** removed a vsock round trip and kept Chromium's network watcher asleep during claim, cutting ~1,500-2,000 page faults and shrinking the recorded working set from 15,698 to 4,690-10,031 pages.
- **`eth0` down and CPU settled before snapshot — kept:** avoided `virtnet_close`/`synchronize_rcu()` on restore (guest `eth0` reconfiguration dropped from 53-135 ms to 0.2 ms) and stopped clones replaying Chromium startup work.
- **Warm browser CDP WebSocket held across the snapshot — kept:** skipped the local `/cdp` upstream handshake, cutting `/cdp` upgrade to 280 page faults and keeping first-command latency flat under 50-clone contention (where fresh local handshakes hit the 5 s timeout).
- **1 vCPU instead of 2 vCPUs — kept (`fcspike boot` default):** eliminated cross-vCPU lock-holder preemption under contention, cutting Firecracker CPU per clone from 230 to 140 ms (single), 680-970 to 290-570 ms (10 clones) and 2,140 to 990-1,090 ms (50 clones).
- **Fault-order working-set prefetch (`auto`) — kept as an option:** pre-compiling `ws.json` once and streaming pages in fault order concurrently on UFFD connect beat sorted-concurrent (415 vs 618 ms at load 75) and prefetch-before-resume (760 ms), hitting 98-99.4% prefetch coverage.
- **No blind backoff after vsock reset — kept the timeout fix, dropped guest-push:** `DialVsock` succeeded on attempt 1 in 15 of 15 restores (Firecracker queues `CONNECT` before `/snapshot/load` returns), and racing a guest-pushed connection was within noise (352 vs 339 ms p50 at load 44); kept the fix that bounds only `DialVsock` (not the accepted RPC) to 3 s so bursts do not abort and retry in-flight calls.
- **Snapshot memory on `tmpfs` or huge pages — dropped:** 4 KiB `tmpfs` matched warm ext4 page cache while pinning 1 GiB of RAM, and `tmpfs` `huge=always` only got 2 MiB of huge pages on this fragmented shared host (`HugePages_Total: 0`).
- **Clock-jump timer storm — no change needed:** probing a 0 s vs +75 h `CLOCK_REALTIME` jump on a settled snapshot differed by only 13 page faults (3,371 vs 3,384; `ClockSettime` took 0.1-2.0 ms) because Linux, Go and Chromium timers run on `CLOCK_MONOTONIC`.

### Bursts

All clones restored at once, with no warm pool. Times are measured from the start
of the burst. The before/after rows ran on the same host capped at 3 CPUs and
12 GiB (`CPUQuota=300%`, `MemoryMax=12G`); the earlier heavy-load spike runs
(load 40-306, `CPUQuota=400%`) are kept below for reference.

| Clones | Run | Memory | vCPUs | Load (start->end) | Ready | CDP ready p50 / p95 / max | Firecracker CPU per clone, p50 | Cores got | PSS per clone (clones/GiB) |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 10 | Before | file | 2 | 8.8->10.4 | 10/10 | 2.85 / 4.34 / 4.34 s | 0.97 s | 2.93 | 40.4 MiB (25.3) |
| 10 | Before | uffd + prefetch | 2 | 10.4->11.7 | 10/10 | 2.61 / 2.95 / 2.95 s | 0.68 s | 2.92 | 88.8 MiB (11.5) |
| 10 | **After** | **uffd + prefetch** | **1** | **9.8->10.9** | **10/10** | **1.25 / 1.79 / 1.79 s** | **0.29 s** | **2.89** | **66.2 MiB (15.5)** |
| 10 | **After** | **file** | **1** | **10.9->15.2** | **10/10** | **1.97 / 2.84 / 2.84 s** | **0.57 s** | **2.93** | **37.5 MiB (27.3)** |
| 50 | Before | file | 2 | 13.5->25.4 | 50/50 | 30.91 / 83.69 / 93.77 s | 2.14 s | 2.97 | 61.5 MiB (16.7) |
| 50 | **After** | **uffd + prefetch** | **1** | **15.2->91.5** | **50/50** | **18.10 / 22.93 / 25.56 s** | **0.99 s** | **2.95** | **58.0 MiB (17.7)** |
| 50 | **After** | **file** | **1** | **91.5->57.3** | **50/50** | **16.60 / 38.63 / 43.42 s** | **1.09 s** | **2.93** | **38.8 MiB (26.4)** |
| 50 | After (smaller 6.6k `ws.json`) | uffd + prefetch | 1 | 19.1->97.5 | 50/50 | 10.94 / 15.07 / 16.97 s | 0.57 s | 2.74 | 39.7 MiB (25.8) |
| 10 | Earlier spike (heavy load) | file | 2 | 73 | 10/10 | 16.3 / 21.2 / — s | 1.36 s | 0.91 | 56-78 MiB (13-18) |
| 50 | Earlier spike (heavy load) | file | 2 | 40 | 50/50 | 124 / 152 / — s | 4.31 s | 1.76 | 70.6 MiB (14.5) |
| 100 | Earlier spike (heavy load) | file | 2 | 155 | 100/100 | 462 / 503 / — s | 6.22 s | 1.44 | 85.5 MiB (12.0) |

In the 10-clone burst, `uffd + prefetch` cut CDP-ready p50 by more than half
(2.61 s -> **1.25 s**) and Firecracker CPU per clone by 57% (0.68 s -> **0.29 s**).
In the 50-clone burst, even though external host load spiked to 91.5 mid-run,
all 50 clones answered CDP in 25.56 s max (**18.10 s** p50, **22.93 s** p95)
with `uffd + prefetch` and 43.42 s max (**16.60 s** p50) with `file`, against
93.77 s max (30.91 s p50, 83.69 s p95) before at load 13.5-25.4. In the 50-clone
`uffd` run at load 91.5, 50 of 50 clones answered their initial `Browser.getVersion`
over the pre-dialed browser WebSocket, while the harness's subsequent second `/cdp`
connection for page evaluation timed out on 37 of 50 clones against the 5 s local
handshake cap (`wsrelay.LocalHandshake`) under that contention; all 50 had unique
kernel `getrandom` and `boot_id` values.

A burst on this host is still limited by CPU. Each clone needs CPU time before it
answers CDP, and the clones queue for the cores the scope gets. Switching to
1 vCPU and shrinking the restore working set cut CPU per clone by 2-3x across
every burst size.

### Memory per clone

PSS of each Firecracker process from `smaps_rollup` when every clone answered CDP
(including the harness's own PSS amortised across the burst in the before/after
table above; Firecracker-only PSS averages 45.0 MiB at 10 clones and 53.1 MiB at
50 clones for `uffd + prefetch`, and 36.5 MiB / 38.5 MiB for `file`). PSS splits
the snapshot's page-cache pages between the clones that map them.

| Case | PSS per clone (Firecracker only) | Private (anonymous) | Clones per GiB |
| --- | --- | --- | --- |
| file, 1 vCPU, 10 clones, idle at ready | 36.5 MiB | 18.7 MiB | 27.3 |
| file, 1 vCPU, 50 clones, idle at ready | 38.5 MiB | 33.7 MiB | 26.4 |
| uffd + prefetch, 1 vCPU, 10 clones, idle at ready | 45.0 MiB | 44.7 MiB | 15.5 (incl. harness) / 22.8 (VMs) |
| uffd + prefetch, 1 vCPU, 50 clones, idle at ready | 53.1 MiB | 53.0 MiB | 17.7 (incl. harness) / 19.3 (VMs) |
| file, 2 vCPU, 100 clones, idle at ready (earlier spike) | 85.5 MiB | 82.6 MiB | 12.0 |
| file, 2 vCPU, 10 clones, after opening test app (earlier spike) | 132.6 MiB | 101.9 MiB | 7.7 |
| forks of a logged-in session running test app, 10 forks (earlier spike) | 191 MiB | 83 MiB | 5.4 |

For comparison, a Docker session uses 224.7 MiB per container on a small page
(4.56 per GiB, [Sessions per GiB](../benchmarks.md#sessions-per-gib)), 240 MiB
idle for the default headful image and 101 MiB for the experimental
headless-shell image ([Memory and CPU per session](../benchmarks.md#memory-and-cpu-per-session)).
With the 1-vCPU snapshot and `file` backend, idle clones fit about 6 times as
many per GiB as default Docker sessions (2.6 times as many as headless-shell),
because clean pages of the snapshot stay shared. `uffd + prefetch` copies each
clone's working set privately, fitting about 19-23 VMs per GiB at ready.

### Live checkpoint and fork

Through the driver, as the session API runs it: a live checkpoint of a
session signed in to the guest's test app, then N forks restored at once and
each rebound to its own token. *Checkpoint* is the `Checkpoint` call. *Source
CDP gap* is the longest wait for a `Browser.getVersion` reply that the source
answered every 20 ms during that call: the pause a client sees. *Ready* runs
from the start of the forks to each fork's first CDP reply through its agent
on its new token. PSS is each fork's Firecracker process after 30 s idle. The
runs were capped at 4 CPUs and 20 GiB with `systemd-run --scope`, on the same
8-vCPU nested-virtualisation host, whose load average from other work was
30-80. Each row notes its load. These runs took full, synced checkpoints, as
the driver did before diff checkpoints; see [Checkpoint pause by
mode](#checkpoint-pause-by-mode) for the pause now.

| Forks | Load | Checkpoint | Source CDP gap | Ready p50 / p95 | PSS per fork, p50 |
| --- | --- | --- | --- | --- | --- |
| 1 | 37 | 2.94 s | 2.97 s | 0.99 / 0.99 s | 306 MiB |
| 10 | 31 | 3.05 s | 3.04 s | 4.16 / 4.51 s | 53.7 MiB |
| 50 | 82 | 2.94 s | 2.92 s | 34.7 / 45.0 s | 34.4 MiB |

- **The source pauses for as long as the full snapshot takes to write.** The
  gap a client saw matched the checkpoint call to within 35 ms, and the
  source then went on with the same session and page. The write covers all
  guest memory (1 GiB here), so the pause grows with the guest's memory size
  and shrinks with the disk's write speed and the free page cache. Separately,
  `TestLiveForkOnKVM` at load about 100 took 6.50 s (gap 6.53 s), and
  `TestDriverOnKVM` took 3.6 s for a file-backed source and 8.8 s for a
  uffd-backed one, whose pages the page server first has to fault in.
- **At 50 forks, latency is bound by CPU on this capped, shared host**, as in
  [Bursts](#bursts): the forks queue for the 4 CPUs the scope allows, minus
  what the other work takes. One fork alone answered CDP in 0.99 s, and in
  `TestDriverOnKVM` single forks answered in 0.82-0.90 s (file-backed
  source) and 0.39-0.42 s (uffd-backed).
- **Memory per fork falls as forks are added,** because PSS splits the
  checkpoint's page-cache pages between the forks that map them. The single
  fork is charged all the pages it read from the checkpoint file. At 50 forks,
  each one's own share is 34.4 MiB.
- `TestLiveForkOnKVM` passed: all 5 forks had the source's cookie,
  `localStorage` and signed-in user, and refused the source's token. A
  change in one fork reached neither the others nor the source. A fork
  reached the host but neither another fork nor the source. The source
  answered CDP after the forks, and a fork still worked after the checkpoint
  was deleted.

### Checkpoint pause by mode

`TestLiveForkBench` with `OPENBASE_FIRECRACKER_TEST_FORKS=1,1,1,10` once per
mode. That's four checkpoints of the same signed-in session in a row: three
with one fork, then one with ten. Each range spans the four.
`OPENBASE_FIRECRACKER_TEST_CHECKPOINTS` picked the mode, and
`OPENBASE_FIRECRACKER_TEST_CHECKPOINT_DIR` the directory: an ext4 volume, or
`/dev/shm`. The runs were capped at 4 CPUs and 20 GiB on the same 8-vCPU
nested-virtualisation host, at a 1-minute load of 6-17 from other work.
*vCPUs stopped* runs from the pause request to the resume reply.

| Checkpoints | Directory | Source CDP gap | vCPUs stopped | Written while stopped | Checkpoint call | One fork ready | 10 forks ready p50 / p95 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| full, synced (before) | disk | 2.72-3.09 s | 2.74-3.10 s | 1024 MiB | 2.74-3.10 s | 0.50-0.72 s | 2.22 / 3.73 s |
| full | disk | 0.67-0.92 s | 0.69-0.92 s | 1024 MiB | 0.69-0.92 s | 0.37-0.90 s | 3.83 / 4.98 s |
| full | tmpfs | 0.53-0.78 s | 0.55-0.80 s | 1024 MiB | 0.55-0.80 s | 0.53-0.61 s | 3.81 / 4.74 s |
| **diff (default)** | disk | **87-158 ms** | 95-141 ms | 19-59 MiB | 1.25-1.62 s | 0.41-0.87 s | 3.30 / 5.69 s |
| diff | tmpfs | 51-74 ms | 43-79 ms | 21-61 MiB | 0.83-3.21 s | 0.38-1.29 s | 2.17 / 3.46 s |

- **Most of the old pause was the fsync.** Without it, a full snapshot of
  1 GiB stopped the source for 0.5-0.9 s.
- **A diff stops it for the dirty pages only:** 19-61 MiB between
  checkpoints here, and 88-168 MiB for a first checkpoint after the browser
  had started and loaded a page. The client-visible pause fell from about
  3 s to under 160 ms on disk, and to under 75 ms on tmpfs.
- **The checkpoint call is longer than the pause.** Most of it is filling
  the holes after the source resumes: 0.6-1.4 s, and once 3.2 s on a tmpfs
  first filled in that run.
- **Fork readiness didn't change beyond this host's noise.** Ten forks
  queue for the four CPUs either way.
- **A uffd-backed source gains the most.** A full checkpoint first faults
  every page in through the page server (8-8.8 s earlier). In
  `TestDriverOnKVM` its diff checkpoint stopped the vCPUs for 63 ms, and the
  file-backed source's for 35 ms.
- **Tracking cost: within noise.** With tracking on, start to healthy was
  1.5-1.6 s and single forks were ready in 0.28-0.61 s. Earlier runs without
  it fell in the same range: 0.5-2.1 s and 0.34-0.90 s. That's not a
  controlled comparison.
- **Correctness.** In `TestDiffCheckpointMatchesGuestMemoryOnKVM`, every
  completed diff equalled guest memory, for both backends and three rounds
  each:
  - the first diff wrote 88 MiB in 140 ms (file) and 168 MiB in 238 ms (uffd);
  - the next ones wrote 52-60 MiB in 63-87 ms.

  Taking the reference full snapshot changed exactly one guest page, the
  vsock event queue's.

### Live fork (spike)

A logged-in session (single-page app with a 50,000-entry object in its heap, a
cookie, `localStorage` and two open WebSockets, one to a server in the VM and one to
the host) was snapshotted while running, then restored as 10 forks at once.

- The source was paused for **4.2 s** while Firecracker wrote its full 1 GiB
  memory file (4.3-8 s in two earlier runs), then resumed and kept working.
- **10 of 10** forks kept the user, heap token, the 50,000 entries, DOM, cookie,
  `localStorage` and the in-VM WebSocket, which went on answering on the same
  connection, checked right after the fork and 4 s later.
- The WebSocket to the host stayed open in every fork but no longer worked (see the
  next section).
- Forks answered CDP at p50 90 s, p95 109 s (load 112-157). Two forks at a lower
  load answered in 1.8-3.6 s.

### Hibernate and wake

One logged-in session was snapshotted to disk and stopped, then restored at the
same address, 10 times: 5 times with the snapshot in page cache and 5 times with
it dropped first. Load was 116-154.

| | Hibernate (pause, write 1 GiB, stop) | Wake to CDP ready |
| --- | --- | --- |
| warm page cache | 6.5-10.1 s | p50 **2.12 s**, max 2.28 s |
| cold page cache | 2.8-3.6 s | p50 **3.79 s**, max 4.17 s |

All 10 wakes kept the login, heap, page and both WebSockets: with the same
address and a short gap, the host's end of the connection was still there.

### What this means for a dedicated host (estimate)

The following is an estimate, not a measurement. On an idle bare-metal host the guest's
memory faults stay in one hypervisor and the clones get whole cores. If a
restore needed the 0.14 s of CPU measured here for a single prefetched 1-vCPU clone, a
burst of 100 would need about 14 CPU-seconds, around 0.25 s of wall time on 64 free
cores. Getting down toward the 50 ms of a Docker warm-pool claim needs bare-metal
virtualisation and shared huge-page prefetching (e.g. `hugetlbfs` with 2 MiB pages)
so guest memory faults stay negligible.

## What a clone shares with its source

A restore copies the whole machine, so anything that was random or unique at
snapshot time is the same in every clone unless something renews it. What the
spike found, with 10 clones of one base snapshot and 10 forks of one running
session:

| | Same in every clone? | What renews it |
| --- | --- | --- |
| Kernel RNG (`getrandom`), `/proc/sys/kernel/random/boot_id` | no, 10 of 10 unique | VM generation ID (kernel reseeds on restore); the identity call rewrites `boot_id` |
| `crypto.getRandomValues`, `crypto.randomUUID` | no, unique | BoringSSL reads the kernel RNG |
| `Math.random` | **yes**, the same sequence in every clone and fork | nothing yet: V8 seeds it once per isolate. A page opened in a new browser context after the restore also repeated it, most likely because Chromium's spare renderer process was started before the snapshot. |
| MAC, IPv4 address | no | identity call before the tap joins the bridge |
| Wall clock | behind by the time since the snapshot (up to 64 min in these runs) until the identity call | identity call sets it from the host; Firecracker's `clock_realtime` restore option needs KVM support that the test host lacked |
| CDP browser-context and target IDs | no | created after the claim |
| TLS sessions | **yes**: every fork resumed the source's TLS session (ticket and keys) from its own address | nothing: clear Chromium's TLS session cache after restore, or snapshot before any TLS connection |
| TCP connections to outside the VM | **yes**, and broken: the socket stays open in the fork, but its packets belong to the source's 4-tuple, so pings time out and no close event fires | destroy them on restore (`ss -K` in the guest) so pages see a close and reconnect |
| TCP connections inside the VM (e.g. a dev server on `localhost`) | yes, and they keep working in every fork | nothing needed |

The forks kept everything the page held: a logged-in single-page app's user,
an object of 50,000 entries, a heap token, DOM nodes, cookie, `localStorage` and an
open WebSocket to a server inside the VM (10 of 10 forks, checked right after
the fork and 4 s later). Hibernate and wake on the same address kept the
external WebSocket too.

## What production needs next

- **Bare-metal KVM hosts.** Nested virtualisation makes every guest page fault
  and many exits trap to the outer hypervisor; see the numbers.
- **The jailer** (chroot, cgroups, seccomp, a uid per VM) instead of running
  Firecracker processes as the control plane's root children, and microVMs that
  survive a control-plane restart (state on disk, re-adopted on start).
- **Renew what a clone shares** (table above): reseed `Math.random` (or disable the
  spare renderer before the snapshot), drop TLS session caches, and kill
  connections to outside the VM on fork.
- **One snapshot per launch class** (viewport, headless, extensions, proxy, CA
  set), built on demand and cached, so the `ErrUnsupported` cases become a slower
  first start instead of a refusal.
- **Shorter live-checkpoint pause.** A full snapshot writes all guest memory (1 GiB)
  while the source is paused (2.9-8.8 s here). Diff snapshots with dirty-page
  tracking write only what changed since the base.
- **Memory reclaim.** The guest never gives memory back: add the balloon device
  with free page reporting, or the guest grows to its full size over time.
- **Egress filtering on the taps**, then `OPENBASE_EGRESS_ALLOW`.

## Co-located workspace (design)

A coding agent often tests a web app it is changing. Today the app runs on the
agent's machine and the browser reaches it through `openbase tunnel`. In a microVM
both can live together:

- **One VM, two tenants.** The guest runs the dev server (any process the user's
  image starts) next to Chromium. Chromium reaches it on `localhost` with no tunnel,
  no CORS or cookie differences from local development, and no network hop.
- **Code and files.** A second block device holds the workspace (`/workspace`),
  so the root filesystem stays the shared, read-only image. Uploads and downloads
  live under `/workspace/files`, the same directory the agent's upload and
  download APIs use, so a file the app writes is a file the browser can upload,
  and a download is a file the code can read. The control plane reaches the
  workspace through the agent over vsock, never by mounting the guest's disk on
  the host while it runs.
- **Fork the whole thing.** A checkpoint covers the dev server's memory, the
  browser and the open connections between them (the spike's in-VM WebSocket
  survived every fork). The workspace disk is copied with reflinks (XFS or btrfs)
  or a copy-on-write overlay per fork, so ten forks of an app with a 2 GiB
  `node_modules` share it. Each fork then tries a different change against the
  same running app and the same page state.
- **Hibernate.** The same snapshot written to disk lets a workspace sleep with its
  dev server, build caches and browser intact and wake in seconds; on the test
  host a 1 GiB VM woke in 1.5-4.2 s.
- **What it needs:** the production items above, a workspace image format, a
  per-session disk quota, and a way for the agent to start and watch the dev
  server (an exec API over vsock).
