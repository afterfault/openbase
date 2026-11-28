# openbase demo recording

[`boot.txt`](boot.txt) and [`boot.json`](boot.json) are one real run each of
`openbase demo` and `openbase demo --json`, recorded back to back on
2026-11-28 with a development build of the CLI (its version is the
`cliVersion` in boot.json) whose demo code is the code in this directory's
commit. Every number comes from that run.

Hardware: an 8-vCPU virtual machine (Intel Xeon Platinum 8280 at 2.70 GHz, 62 GB RAM) running Ubuntu 24.04 (Linux 6.8) and Docker 29.1.3. The machine was shared with other work at the time (load average about 14.4), and the browser image was already built locally. The control plane ran as `openbase serve` on the same
machine, with Postgres 17 in a container and the browser image
`openbase/browser` built from the same commit; the CLI talked to it over
`http://127.0.0.1`.

Times depend on the machine and on what else it is doing, so rerun the demo on
your own hardware rather than quoting these numbers as typical. To record again:

```sh
openbase demo > docs/demo/boot.txt
openbase demo --json > docs/demo/boot.json
```
