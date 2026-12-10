### Firecracker runtime

- Checkpoint and fork work on the experimental Firecracker runtime. A
  checkpoint is live: the session is paused only while its memory snapshot is
  written, then keeps running with its clients, and the checkpoint reports
  `sourceEnded: false`.
- `POST /v1/sessions/{id}/fork` on Firecracker forks the whole running
  machine: each fork keeps the source's tabs, page state, cookies and
  storage, gets its own address and token, and the source keeps running.
- `DELETE /v1/x/checkpoints/{id}` frees a Firecracker checkpoint's files at
  once.
- A session in safe-action mode cannot be live-checkpointed or live-forked
  while it holds requests awaiting a decision: the call answers `409` naming
  them, and they stay pending instead of being rejected.
- Forking a Firecracker checkpoint on a server replica other than the one that
  took it answers `409` (the checkpoint is held by another server replica).
- A live checkpoint on Firecracker pauses its source for well under a second:
  about 0.1 s on the test host, down from about 3 s. While paused, it writes
  only the memory the guest changed since its last snapshot or restore, and
  it copies the rest after the source resumes. The pause no longer grows with
  guest memory size. `OPENBASE_FIRECRACKER_CHECKPOINTS=full` brings back full
  snapshots and turns off the dirty page tracking this needs.
- `OPENBASE_FIRECRACKER_CHECKPOINT_DIR` sets where Firecracker checkpoints
  are written. It defaults to `OPENBASE_FIRECRACKER_DIR/checkpoints`; a tmpfs
  directory shortens the pause further.
  - A checkpoint that wouldn't fit there fails before the source pauses.
  - With diff checkpoints, the control plane refuses to start on a directory
    whose filesystem can't keep sparse-file holes page by page, such as a
    tmpfs with huge pages, and names the directory.
- Firecracker checkpoints are no longer synced to disk. A fork of a
  checkpoint written before the host restarted is refused.
- The control plane refuses to start with an `OPENBASE_FIRECRACKER_DIR` too long
  for the microVM sockets made under it (Unix socket paths are limited to 108
  bytes), naming the directory, instead of failing each start with
  "firecracker exited before its API socket opened".
