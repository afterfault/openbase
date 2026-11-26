# Modal runtime

`OPENBASE_RUNTIME=modal` runs each session in its own [Modal](https://modal.com)
Sandbox instead of a local container or Pod. The control plane stays where it is
(a VM, Kubernetes, your laptop); only the browsers move to Modal. The runtime is
off by default and is new: treat it as a preview.

Use it when you want browsers that scale past one host without running a
cluster, and you can give the control plane a public HTTPS address.

## How it works

- **One sandbox per session**, created from a Modal image built from
  `images/browser/Dockerfile` (same Chromium, same agent). Each sandbox gets
  `OPENBASE_SESSION_CPUS` and `OPENBASE_SESSION_MEMORY` (default 2 CPU, 2 GiB),
  a hard lifetime (`OPENBASE_MODAL_MAX_LIFETIME`) and an idle timeout
  (`OPENBASE_MODAL_IDLE_TIMEOUT`), so Modal itself ends a sandbox the control
  plane forgot. Modal counts only tunnel and exec traffic as activity, so a
  `keepAlive` session, which may wait with no client for hours, gets no idle
  timeout: the session's own timeout ends it, and the lifetime bounds it.
  The agent runs as the image's unprivileged user (uid 10001).
- **The agent is reached through an encrypted Modal tunnel** on its port 9223.
  The tunnel accepts connections only from `OPENBASE_MODAL_INBOUND_CIDRS`, the
  control plane's egress addresses, and the agent still requires the
  per-session token on every request. Clients never see the tunnel: they connect
  to the control plane's gateway as with every runtime.
- **The agent calls back** to `OPENBASE_INTERNAL_URL` (usage, violations,
  extensions, contexts). With Modal it must be an `https` URL the sandboxes can
  reach; serve the internal listener behind TLS on a public address.
- **Every sandbox is tagged** `openbase=1`, `openbase-installation=<name>` and
  `openbase-session=<id>` (plus `openbase-run` in tests and benchmarks). The
  control plane lists, watches and sweeps only by these tags inside its own app
  (`OPENBASE_MODAL_APP`, default `openbase-sessions`), so it never touches
  other sandboxes in the same Modal workspace or environment. A tagged sandbox
  whose session this installation's database does not know is left alone too
  (another deployment sharing the tags may own it); `openbase modal sweep`
  removes those by hand. Name apps with an `openbase-` prefix.
- **The Modal workspace is the trust boundary.** Tags keep OpenBase from
  touching what it does not own; they do not keep others out. Anyone holding a
  token for the workspace can list, exec into, snapshot or terminate session
  sandboxes and read their tunnel URLs (the agent token still guards the
  agent itself), and can publish an image under the name OpenBase starts. Use
  a workspace (or at least an environment) dedicated to OpenBase, give the
  control plane its own token, and pin the image by its `im-...` ID, which
  `openbase modal image` prints, rather than by name.
- **Lifecycle.** Modal has no event stream, so the driver polls its sandbox
  list every 5 s and inspects a session whose sandbox left it; the leader's
  sweep (every 20 s) terminates tagged sandboxes no session owns. A sandbox
  that dies mid-session ends it as `ERROR` / `session_lost`, and one that never
  opens its tunnel within a minute fails the create with `503`.

## Setup

1. Create a Modal token for the workspace and export it as `MODAL_TOKEN_ID` and
   `MODAL_TOKEN_SECRET` (or use the Modal CLI's profile). OpenBase reads no
   Modal secret from `OPENBASE_*` settings and never logs it.
2. Build and publish the image (the content hash is the tag, so an unchanged
   build is reused):

   ```sh
   CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /tmp/openbase-agent ./cmd/openbase-agent
   openbase modal image --agent /tmp/openbase-agent
   # prints OPENBASE_MODAL_IMAGE=im-... (the immutable ID; the name
   # openbase-browser:v<hash> works too, but whoever can publish in the
   # workspace can repoint it)
   ```

   The build context is `images/browser`: a `COPY` whose source leaves it (an
   absolute path, `..`, or a symlink to outside) is refused.

3. Configure the control plane:

   ```sh
   OPENBASE_RUNTIME=modal
   OPENBASE_MODAL_IMAGE=im-...
   OPENBASE_MODAL_INBOUND_CIDRS=203.0.113.10/32     # the control plane's egress IPs
   OPENBASE_INTERNAL_URL=https://control.example.com # reachable from Modal, TLS
   ```

Every Modal sandbox gets a new tunnel hostname, so each session's first
connection needs a DNS lookup that no cache holds. Use a resolver that answers
lookups in parallel: on a host whose systemd-resolved answered new names one
at a time, a burst of 90 sessions took 35.5 s to all answer CDP through it,
against 6.5 s with direct DNS (best case: fast parallel resolver;
[benchmarks](../benchmarks.md#modal)). The gateway
allows 20 s for the TLS handshake to a remote agent (5 s for a local one) and
logs a failed dial with the session ID.

`openbase modal sweep --run ID` terminates one test or benchmark run's
sandboxes; `openbase modal sweep --all` terminates every sandbox of this
installation, live sessions included, so run it only with the control plane
stopped. One of the two flags is required.

## Settings

| Setting | Default | Meaning |
| --- | --- | --- |
| `OPENBASE_MODAL_IMAGE` | required | Published image name or `im-...` ID. |
| `OPENBASE_MODAL_INBOUND_CIDRS` | required | Sources allowed to open a session tunnel: the control plane's egress addresses. IPv4 prefixes shorter than /16 and IPv6 shorter than /48 (`0.0.0.0/0`, `::/0`) are refused at start-up. |
| `OPENBASE_MODAL_INBOUND_ALLOW_BROAD` | `false` | Accept such broad inbound prefixes, leaving the agent token as the only guard. |
| `OPENBASE_MODAL_ENVIRONMENT` | the token's default | Modal environment. |
| `OPENBASE_MODAL_APP` | `openbase-sessions` | App holding the sandboxes. |
| `OPENBASE_MODAL_INSTALLATION` | `openbase` | Tag value that scopes lists and sweeps; give each installation sharing an app its own. |
| `OPENBASE_MODAL_MAX_LIFETIME` | `6h` | Hard sandbox timeout, 1m-24h, whole seconds. Keep it at or above your longest session timeout. |
| `OPENBASE_MODAL_IDLE_TIMEOUT` | `15m` | Modal ends a sandbox with no tunnel or exec traffic for this long, 10s up to the lifetime, whole seconds. Not applied to `keepAlive` sessions. |
| `OPENBASE_MODAL_EGRESS` | `public` | Outbound allowlist at Modal's layer: `public` (every public IPv4 range), `none` (only the control plane) or a list of public CIDRs. |
| `OPENBASE_MODAL_SNAPSHOTS` | `false` | Turns on memory snapshots and the experimental checkpoint and fork API below. |

## Network egress

The agent's egress proxy enforces sessions' proxies, `allowedDomains` and
navigation policies as on every runtime. Modal adds an allowlist underneath it,
at the sandbox's network layer, which never widens what the session allows:

- By default the allowlist is every public IPv4 range, so private, loopback,
  link-local (cloud metadata, 169.254.169.254) and other special ranges are
  unreachable even to code that bypasses the proxy. IPv6 is not listed and so
  is blocked. Verified on Modal: 1.1.1.1:443 connects; 169.254.169.254, 10/8 and
  192.168/16 do not.
- `browserSettings.allowedDomains` becomes a Modal domain allowlist (each
  domain and its subdomains, plus the control plane and the session's proxies).
  Measured on Modal: a TCP connect to any address on port 443 is answered by
  Modal's filter, which then connects to the TLS session's SNI name if it is
  on the list and resets the connection otherwise (no SNI, a foreign name).
  The dialled address is never used: an allowed name sent to 1.1.1.1 reaches
  the allowed host. Every other port and address, private ranges and
  169.254.169.254 included, is closed. No CIDR allowlist is added beside the
  domain list: Modal allows what either list allows, so a "floor" of public
  ranges would open them all again.
- `OPENBASE_MODAL_EGRESS=none` leaves the sandbox only the control plane (a
  domain allowlist of its host); measured: private, metadata and public
  addresses are all closed.
- What Modal cannot enforce at least as strictly is refused with `400` and the
  reason, never run with a weaker policy: a proxy on a private or special
  address, an IP-address proxy together with `allowedDomains`,
  `allowedDomains` together with `OPENBASE_EGRESS_ALLOW` ranges, private
  `OPENBASE_EGRESS_ALLOW` ranges (refused at start-up), and wildcard or IP
  entries in `allowedDomains`.

## Not supported on Modal

Each is refused with a clear error, not silently ignored:

- Warm pools (`OPENBASE_WARM_POOLS`): refused at start-up.
- Functions (`/v1/x/functions`), which need a volume shared with a function container.
- A control plane on a private address, or an `http` internal URL.

## Experimental: checkpoint and fork

With `OPENBASE_MODAL_SNAPSHOTS=true`, two OpenBase-only endpoints copy a running
browser, memory included:

```
POST   /v1/x/sessions/{id}/checkpoint      -> 201 {id, sessionId, createdAt, expiresAt, sourceEnded: true}
GET    /v1/x/checkpoints/{id}              -> the checkpoint and its forks
POST   /v1/x/checkpoints/{id}/fork {count} -> 201 {checkpointId, sessions: [...], failed, error}
DELETE /v1/x/checkpoints/{id}              -> 204
```

What happens:

- **A checkpoint ends its source session.** Modal terminates a sandbox when it
  takes its memory snapshot, so the source ends `COMPLETED` with detail
  `checkpointed` and clients connected to it are disconnected. The snapshot
  runs to the end even if the client gives up on the request (up to five
  minutes); when it fails, the session goes on if its sandbox survived.
- **A fork is a new session** (new ID, connect URL and signing key) whose
  sandbox is restored from the memory snapshot. Its browser is the source's
  browser at the moment of the checkpoint: the same tabs, the page's
  JavaScript heap, cookies, localStorage and sessionStorage, and the same
  viewport. The agent is re-identified as the new session before the fork is
  returned, so the source's token stops working on it. Forks then diverge
  independently. `count` is 1 to 50 per request and counts against the
  project's concurrency; when only some forks start, `sessions` lists those
  and `failed`/`error` say why the rest did not; only the started forks
  are listed on the checkpoint. A fork keeps the source's idle setting
  (none for `keepAlive`).
- **Memory snapshots expire after 7 days** (`410` after that), and the
  checkpoint record is deleted by the leader's cleanup soon after. `DELETE`
  removes the record at once; Modal's SDK has no call to delete a snapshot, so
  the snapshot itself lives until Modal's retention ends it, unreachable
  through OpenBase. Checkpoint records go with their project (a foreign key
  cascade), the same as its sessions.
- **A restored sandbox keeps the image, tunnel and egress settings it was
  snapshotted with.** If the operator changed the image, the inbound or egress
  allowlists or the timeouts since, forking is refused with `409` rather
  than starting forks under the old policy.
- Fork requests
  need nothing in the body but `count`; a fork inherits the source's
  viewport, keepAlive, region and timeout.

What does not survive or is refused:

- Live WebSocket connections (CDP clients, the live view): they belong to the
  ended source; reconnect to each fork with its own connect URL.
- In-flight network requests and anything a page holds open to a server
  (WebSockets, SSE, long polls): the restored sandbox has new network
  connections, so pages see them drop and must reconnect.
- Wall-clock time jumps: timers and `Date.now()` continue from the restore.
- Recording: a recorded session cannot be checkpointed (create it with
  `browserSettings.recordSession: false`), and forks are never recorded.
- Sessions with a persisted context, function sessions and sessions with
  proxies or a navigation policy cannot be checkpointed yet (`400` with the
  reason).
- Downloads, uploads and logs of the source stay with the source session.

Errors: `501` when checkpoints are off, `409` when the session is already being
checkpointed or released or the checkpoint predates a settings change, `404` for another project's checkpoint, `400` for a
count outside 1-50 or a setting a fork cannot take.

## Tests

Unit tests use a fake Modal client (`internal/runtime/modal/driver_test.go`):
create failures, a tunnel that never opens, a sandbox that dies mid-session,
sweeper races, egress refusals, the never-widen mapping, build-context
escapes and keepAlive idle settings. `internal/session/checkpoint_test.go`
covers checkpoint, fork, restore and rebind with fake runtime and store. Real-Modal
integration tests run only with a token and a published image and skip with
the reason otherwise; CI holds no Modal secret:

```sh
MODAL_TOKEN_ID=... MODAL_TOKEN_SECRET=... \
OPENBASE_TEST_MODAL_IMAGE=openbase-browser:v<hash> OPENBASE_TEST_MODAL_INBOUND=<your IP>/32 \
go test -tags integration -run 'Modal' ./internal/runtime/modal ./cmd/openbase
```

Benchmarks against local Docker are in [benchmarks.md](../benchmarks.md#modal).
