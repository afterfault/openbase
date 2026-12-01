### Out of memory costs a tab, not the session

- When a page runs its sandbox out of memory, the kernel kills that tab's
  renderer, and the session now stays running: the tab reloads on its next
  call. Before, any out-of-memory kill in the sandbox ended the session as
  `out_of_memory`. A sandbox that stops after running out of memory still
  ends the session with that reason.
