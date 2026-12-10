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
  small init (`fcinit`) that starts the agent warm, waits until the agent's
  Chromium answers, and takes a full snapshot: `vm.snap` (device state, 20 KiB) and
  `mem.snap` (guest memory, 1 GiB for the default 2 vCPU, 1 GiB VM). `base.json` next
  to them records the warm agent's pool token, the control-plane URL it calls
  back to and its launch settings.
- **Start = restore + claim.** The driver gives the session a network slot (tap
  device, MAC and IPv4 address from `OPENBASE_FIRECRACKER_SUBNET`), starts a
  Firecracker process, loads the snapshot with the tap and vsock overridden,
  and sends the guest an identity call over vsock. The guest takes its new MAC
  and address, sets its clock from the host, and the kernel reseeds its RNG from
  the VM generation ID that changes on every restore. The driver then claims the
  warm agent with the session's token over the same vsock channel, exactly like a
  Docker warm pool claim; from then on the agent refuses the snapshot's pool token.
  Only then does the tap join the bridge, as an isolated port, so two clones never
  answer for the same address and no clone on the network still accepts the shared
  pool token.
- **Guest memory** comes from the snapshot file in one of two ways:
  - `OPENBASE_FIRECRACKER_MEMORY=file` (default): Firecracker maps `mem.snap` privately.
    Pages a clone only reads stay in the host page cache, shared by every clone;
    a clone pays only for the pages it writes.
  - `uffd`: memory is anonymous and filled on fault by a userfaultfd page
    server in the control plane. If the snapshot directory has a `ws.json`
    (the pages a restore touched, recorded with `fcspike burst -record`), those
    pages are copied in before the guest runs. Each clone owns every page it
    touched, so this trades memory sharing for fewer faults.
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
| `OPENBASE_FIRECRACKER_MEMORY` | `file` | `file` or `uffd` |
| `OPENBASE_FIRECRACKER_CHECKPOINT_TTL` | `1h` | how long a checkpoint is kept |
| `OPENBASE_FIRECRACKER_CHECKPOINT_DIR` | `OPENBASE_FIRECRACKER_DIR/checkpoints` | where checkpoints are written; each takes as much room as guest memory. A tmpfs directory also works |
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
guest, so the microVMs ran under nested virtualisation. Other workloads kept its
load average between 40 and 300 and its CPU pressure between 60% and 95% for the
whole run. The runs were capped at 4 CPUs and 12 GiB with
`systemd-run --scope`, but the scope only got 0.3-1.8 cores, because other cgroups
competed for the same CPUs (it was hardly ever throttled by its own quota).
Each run notes its host load. Firecracker 1.18.0, a 6.1 guest kernel, 2 vCPUs
and 1 GiB per microVM, and Chromium from `openbase/browser` in headless mode. Restore to
CDP ready runs from the moment the harness starts the Firecracker process to the
first `Browser.getVersion` reply through the claimed agent. Reproduce with
[bench/firecracker](../../bench/firecracker/README.md).

### One session

| Memory | Page cache | Restore to CDP ready | Snapshot loaded | Firecracker CPU |
| --- | --- | --- | --- | --- |
| file | warm | 1.04-2.96 s (5 runs, p50 2.09 s) | 28-94 ms | 0.74-1.04 s |
| uffd | warm | 2.51-3.77 s (2 runs) | 27-49 ms | 1.16-1.45 s |
| uffd + prefetch | warm | **0.93**-1.64 s (3 runs) | 23-163 ms | 0.35-0.49 s |
| file | cold | 3.55 s | 56 ms | 1.32 s |
| uffd + prefetch | cold | 3.48 s | 69 ms | 0.82 s |

The fastest run, phase by phase: snapshot loaded and vCPUs running at 163 ms,
identity call answered at 489 ms (77 ms of it inside the guest), claim done at
739 ms, first CDP reply at 928 ms. Loading the snapshot is fast; what takes the
time is the guest getting its memory back and the browser running again, and on
this host that is CPU time. Prefetching the 91 MiB working set (23,387 pages,
recorded once) cut a restore's CPU by about two thirds against faulting the same
pages one at a time.

### Bursts

All clones restored at once, with no warm pool. Times are measured from the start
of the burst.

| Clones | Memory | Load at start | Ready | CDP ready p50 / p95 | Firecracker CPU per clone, p50 | Cores the scope got |
| --- | --- | --- | --- | --- | --- | --- |
| 10 | file | 73 | 10/10 | 16.3 / 21.2 s | 1.36 s | 0.91 |
| 10 | file | 138 | 10/10 | 66.2 / 76.7 s | 2.79 s | 0.48 |
| 10 | uffd | 115 | 10/10 | 268 / 318 s | 9.61 s | 0.38 |
| 10 | uffd + prefetch | 163 | 10/10 | 208 / 229 s | 5.79 s | 0.30 |
| 10 | uffd + prefetch | 306 | 10/10 | 133 / 144 s | 4.43 s | 0.35 |
| 50 | file | 40 | 50/50 | 124 / 152 s | 4.31 s | 1.76 |
| 50 | uffd + prefetch | 113 | 50/50 | 509 / 547 s | 9.16 s | 0.92 |
| 100 | file | 155 | 100/100 | 462 / 503 s | 6.22 s | 1.44 |

uffd clones at 100 would need about 13 GiB of private memory (133.5 MiB each at 50), more
than the 12 GiB the runs were capped at, so the 100-clone burst used the file
backend only.

A burst on this host is limited by CPU. Each clone needs a few CPU-seconds before it
answers CDP, and the clones queue for the fraction of a core the host leaves them.
CPU per clone grows with contention, from 0.35-1.4 s alone to 3-10 s in a crowd:
67-83% of it is guest time, which under nested virtualisation includes the outer
hypervisor handling the guest's memory faults, and two-vCPU guests likely also
spin on locks held by a descheduled vCPU. The rest is host-kernel time.

### Memory per clone

PSS of each Firecracker process from `smaps_rollup` when every clone answered CDP.
PSS splits the snapshot's page-cache pages between the clones that map them.

| Case | PSS per clone | Private (anonymous) | Clones per GiB |
| --- | --- | --- | --- |
| file, 10 clones, idle at ready | 56-78 MiB | 34-54 MiB | 13-18 |
| file, 50 clones, idle at ready | 70.6 MiB | 64.9 MiB | 14.5 |
| file, 100 clones, idle at ready | 85.5 MiB | 82.6 MiB | 12.0 |
| file, 10 clones, after each opened the test app in a new browser context | 132.6 MiB | 101.9 MiB | 7.7 |
| uffd (with or without prefetch), 10 clones, idle at ready | 115-127 MiB | all of it | 6.3-6.9 |
| uffd + prefetch, 50 clones, idle at ready | 133.5 MiB | all of it | 7.3 |
| forks of a logged-in session running the test app, 10 forks | 191 MiB | 83 MiB | 5.4 |

For comparison, a Docker session uses 224.7 MiB per container on a small page
(4.56 per GiB, [Sessions per GiB](../benchmarks.md#sessions-per-gib)), 240 MiB
idle for the default headful image and 101 MiB for the experimental
headless-shell image ([Memory and CPU per session](../benchmarks.md#memory-and-cpu-per-session)).
With the file backend, idle clones fit 3-4 times as many per GiB as Docker
sessions, because clean pages of the snapshot stay shared. Once each clone loads
a page, that drops to about 1.7 times, and uffd clones, which copy every page they
touch, fit about 1.4 times as many. The snapshot runs Chromium headless, so compare it with the headless-shell
image too: against that, idle file-backend clones fit about 1.3-1.8 times as many
per GiB.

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
restore needed the 0.35 s of CPU measured here for a single prefetched clone, a
burst of 100 would need about 35 CPU-seconds, about 0.6 s of wall time on 64 free
cores. Each session would still take hundreds of milliseconds to answer CDP, not
the 50 ms of a Docker warm-pool claim: the snapshot itself loads in tens of
milliseconds, but the guest's memory and the browser have to come back before
CDP answers. Getting there needs the working set in memory before the restore
(a prefetch shared across clones, or huge pages), and the claim done inside the
snapshot so that only the token changes.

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
