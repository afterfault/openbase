### Firecracker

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
