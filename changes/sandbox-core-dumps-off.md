### Sandboxes

- Core dumps are off for every process in a session sandbox and function container. On hosts whose `kernel.core_pattern` pipes to `systemd-coredump` or `apport`, a renderer crash was reported minutes late (the crashed process stayed alive while the host read its memory) and its dump, holding the page's memory, was kept on the host's disk; the crash is now reported within milliseconds and nothing is written to the host.
