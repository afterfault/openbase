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
