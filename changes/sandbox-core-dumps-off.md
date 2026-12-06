### Sandboxes

- Core dumps are off for every process in a session sandbox and function container. On hosts whose `kernel.core_pattern` pipes to a handler such as `systemd-coredump`, a renderer crash was reported minutes late (the crashed process stayed alive while the host read its memory) and its dump, holding the page's memory, was kept on the host's disk; the crash is now reported within milliseconds and no core dump is written.
