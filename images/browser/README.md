# Running the OpenBase browser image

Build from the repository root with `make image`. The image runs as UID and GID
10001. Its entrypoint starts `tini` as PID 1 and `openbase-agent` as its child.
Give each session its own container and its own writable mounts.

| Mount | Docker settings used in integration | Contents |
| --- | --- | --- |
| `/tmp` | `--tmpfs /tmp:rw,nosuid,nodev,noexec,mode=1777,size=512m` | X11 socket and lock, private agent directory, Chromium profile, browser home, caches, runtime files and unpacked extensions |
| `/dev/shm` | `--shm-size 256m` | Docker's private shared-memory tmpfs for Chromium renderers |

The rest of the image runs with `--read-only`. Docker supplies the standard
virtual filesystems and container network configuration. Keep the default
private IPC and PID namespaces. The following invocation expects the four
session variables in the calling environment and an existing private network.
The control URL must be reachable from that network.

```sh
docker run --rm --name openbase-browser-example \
  --network "$SESSION_NETWORK" --read-only \
  --cap-drop ALL --security-opt no-new-privileges \
  --security-opt "seccomp=$PWD/images/browser/seccomp-chromium.json" \
  --tmpfs /tmp:rw,nosuid,nodev,noexec,mode=1777,size=512m --shm-size 256m \
  --memory 1g --memory-swap 1g --cpus 2 --pids-limit 256 \
  -e OPENBASE_SESSION_ID -e OPENBASE_AGENT_TOKEN \
  -e OPENBASE_CONTROL_URL -e OPENBASE_SESSION_CONFIG openbase/browser:dev
```

The control plane connects to port 9223 on the private session network.
Every agent request requires the session bearer token. Chromium listens on
loopback port 9222. The runtime should send SIGTERM and allow at least seven
seconds for shutdown.

`seccomp-chromium.json` is adapted from Moby's Apache-2.0 profile shipped in
Docker Engine 29.1.3. OpenBase adds rules for Chromium's namespace sandbox.
The browser image guide records the syscall changes, host settings, update
procedure and live verification.
[Moby profile](https://github.com/moby/profiles/blob/seccomp/v0.1.0/seccomp/default.json)
· [Browser image guide](../../docs/browser-image.md)
