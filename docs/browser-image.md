# Browser image and CDP gateway

The image ships Debian 13 Chromium `156.0.8078.129-1~deb13u1` (trixie-security, snapshot `20261209T000000Z`), Xvfb, tini, iptables and nft (which load the [session firewall](security-model.md#who-can-reach-a-running-browser)),
Liberation fonts, Noto CJK and Noto Color Emoji. Debian publishes Chromium
security updates and its open-source build supports unpacked extensions.
The build pins both base-image digests, the Debian archive timestamp and the
Chromium package version. The Go compiler runs in the builder stage. The image
is published for linux/amd64 and linux/arm64 ([Architectures](#architectures)). On amd64,
Docker Engine 29.1.3 reported 403 MB of image content and 1.35 GB of disk usage.
[Debian snapshot](https://snapshot.debian.org/package/chromium/156.0.8078.129-1~deb13u1/)
· [Chromium extension loading announcement](https://groups.google.com/a/chromium.org/g/chromium-extensions/c/1-g8EFx2BBY)

## Architectures

Every release publishes the browser, server and functions images as one
manifest list per tag with a linux/amd64 and a linux/arm64 image, so
`docker pull` (and `openbase up`) takes the host's own: Apple Silicon Macs
(Docker Desktop, OrbStack, colima), Graviton and other arm64 Linux hosts run
the images natively, without emulation.

Both architectures install the same Debian package, `chromium` at the
version in `ARG CHROMIUM`, from the same `ARG SNAPSHOT`. Debian builds
Chromium from one source package for amd64 and arm64, so the two images ship
the same Chromium release, with the same version string, brands and
features; only the machine code differs. `scripts/chromium-bump.sh` moves
the pin only to a version Debian has for both architectures (and for
`chromium-common` and `chromium-headless-shell`), so the images never ship
different Chromium releases per architecture.

Chrome for Testing is not an option for this image on either architecture:
it has no linux-arm64 build, and it is Google-branded.

What a page sees differs by architecture only where Chromium reports the
machine. Without stealth, a session keeps Chromium's own Linux identity:
`navigator.platform` is `Linux x86_64` on amd64 and `Linux aarch64` on
arm64, and the `architecture` client hint is `x86` or `arm`; the
`User-Agent` string says `X11; Linux x86_64` on both, as Chromium's reduced
user agent does. A stealth session's override replaces all of these with
Chrome on 64-bit Windows (`Win32`, `architecture` `x86`, `bitness` `64`) on
both architectures ([stealth](stealth.md)), and its TLS and HTTP/2
fingerprint is the Chromium in the image on each.

The Go agent is cross-compiled for the target in a builder stage that runs on
the build host's platform; only the Debian package installation runs under
QEMU when an amd64 host builds the arm64 image. To build one architecture
locally:

```sh
docker buildx build --platform linux/arm64 -f images/browser/Dockerfile -t openbase/browser:arm64 --load .
```

## Browser startup

The default session uses an Xvfb display of a common desktop size that the
whole window fits on; the viewport is the one requested.
`headless: true` selects `--headless=new` and omits Xvfb. The agent launches
the packaged Chromium executable directly with a fresh, private profile.
Browser and display processes receive a separate environment containing the
display, private home and locale settings. The entrypoint transfers the session bearer token through a one-use pipe
before executing tini. The token is absent from the initial environments of
both long-lived service processes.

| Setting | Purpose |
| --- | --- |
| `--remote-debugging-address=127.0.0.1 --remote-debugging-port=9222` | Expose raw CDP only inside the container. The gateway reaches the authenticated agent. |
| `--user-data-dir` | Isolate profiles, cookies and preferences per session. |
| `--window-size` and `Browser.setContentsSize` | Set the window at startup, then size its content area in CSS pixels before publishing readiness. |
| `--no-first-run --no-default-browser-check` | Keep startup dialogs off the initial page. Chromium uses its native CDP behavior and receives no automation switch. |
| `--disable-sync --disable-background-networking` | Limit browser-initiated background traffic. |
| `--force-webrtc-ip-handling-policy=disable_non_proxied_udp` | Limit WebRTC UDP to proxied connections. |
| `--enable-unsafe-swiftshader` | Allow Chromium's SwiftShader software renderer, so pages get WebGL and WebGL2 in a container without a GPU. On by default; `browserSettings.softwareWebGL: false` (or `OPENBASE_BROWSER_SOFTWARE_WEBGL=false` for every session) leaves it out, and pages then get no WebGL context. See [Software WebGL](#software-webgl). |
| `--enable-features=WebMCP` | Give every page `document.modelContext`, so it can declare tools for agents. Only with `OPENBASE_BROWSER_WEBMCP=true`, never for stealth sessions. See [webmcp.md](webmcp.md). |
| `--lang`, profile language preferences, `TZ`, `--user-agent` | Apply the session's locale, timezone and requested user agent. |
| `--load-extension` and `--disable-extensions-except` | Load the session's unpacked extensions. |

Downloads land in the session's `downloads/` directory. Once Chromium is
ready, the agent sets `Browser.setDownloadBehavior` to `allow` on a private
CDP connection. Without that, Chromium holds a file fetched over plain HTTP as
an unconfirmed `.crdownload`, and it blocks a page's later automatic downloads
behind a prompt. Chromium resets the behavior when the connection that set it
closes, so the agent applies it again after the last client disconnects. A
client that sets its own behavior keeps it while it stays connected.

Three rules narrow what the agent re-applies:

- A client that sets `deny` keeps it after it disconnects. The agent re-applies
  `deny`, never `allow`, until a client sets another behavior.
- When no client has been connected for ten minutes (the gateway's idle
  timeout), the agent hands the decision back to Chromium (`default`), so an
  abandoned `keepAlive` session prompts again instead of saving every file.
- Each session may store at most `OPENBASE_DOWNLOAD_MAX_FILES` files (200) and
  `OPENBASE_DOWNLOAD_MAX_SESSION_BYTES` in total (2 GiB), on top of the
  per-file `OPENBASE_DOWNLOAD_MAX_BYTES`. Once the control plane refuses a
  download for reaching a session cap (HTTP 429), the agent sets `deny` for
  the rest of the session.

The agent's private connection retries after a dropped socket with backoff
(0.25 s, 1 s, 4 s) and gives each command 30 seconds to answer, so a slow
reply delays the guard rather than stopping it.

The agent fetches each archive from the configured control-plane origin with
its bearer token. Redirects fail. Each compressed archive and its total
uncompressed contents are limited to 50 MiB and 5,000 entries. Extraction
uses a private directory, rooted file operations and exclusive file creation.
The agent rejects traversal, absolute paths, symbolic links and special files.
A wrapping folder around the manifest is supported.

## Sandbox boundary

In the integration configuration the browser runs as UID 10001 with all
container capabilities dropped, a read-only root filesystem and
`no-new-privileges`. The private tmpfs mounts and resource limits are listed in
the image run instructions. [Runtime settings](../images/browser/README.md)

The seccomp profile starts with Moby's `seccomp/v0.1.0` default. It adds
`clone` filters for user, PID and network namespaces with the correct flags
argument on s390, permits `unshare(CLONE_NEWUSER)`, and permits the kernel to
evaluate `chroot`. Chromium uses its child user namespace to relinquish
filesystem access. The outer container has zero effective capabilities.
Moby's existing filters still govern `clone3`, `setns` and mounts. To see
what the profile refuses in a running session, or to tighten it, see
[sandbox-debugging.md](sandbox-debugging.md).
[Moby default](https://github.com/moby/profiles/blob/seccomp/v0.1.0/seccomp/default.json)
· [Chromium namespace sandbox](https://chromium.googlesource.com/chromium/src/+/refs/heads/main/sandbox/linux/services/namespace_sandbox.cc)
· [Chromium filesystem sandbox](https://chromium.googlesource.com/chromium/src/+/refs/heads/main/sandbox/linux/services/credentials.cc)

On Ubuntu 24.04, kernel `6.8.0-138-generic`, Docker 29.1.3 applied
`docker-default (enforce)`. The host reported
`kernel.apparmor_restrict_unprivileged_userns=0`. With Docker's built-in
seccomp profile and the same capability restrictions, Chromium exited 1
and reported “No usable sandbox!” With the image's profile, a real page at
`chrome://sandbox` reported the following.

```text
Layer 1 Sandbox       Namespace
PID namespaces        Yes
Network namespaces    Yes
Seccomp-BPF sandbox   Yes
Seccomp-BPF sandbox supports TSYNC   Yes
```

PID 1 was `tini`. Its process status reported `CapEff: 0000000000000000`,
`NoNewPrivs: 1` and `Seccomp: 2`. The integration test checks those values,
checks the renderer sandbox and looks for zombie processes after closing pages.
On a host that restricts user namespaces through AppArmor, verify the local
profile permits the browser's user namespace before admitting sessions. A
startup failure leaves the agent unhealthy and the sandbox stays enabled.

Core dumps are off for every process in the sandbox: the Docker runtime
starts each sandbox and function container with a core size limit of 0, and
the agent sets the same limit, soft and hard, before it starts Chromium, for
runtimes where the container's limits cannot be set. A core dump is written by
the host's kernel, outside the sandbox. Where `kernel.core_pattern` pipes to a
handler such as `systemd-coredump` (the default wherever it is installed), a
crashed renderer otherwise stays alive until the host has read its whole
memory, so the crash reaches CDP clients (`Inspector.targetCrashed`) and
crash reports minutes late, and the dump, which holds the page's memory, is
kept on the host's disk. On a GitHub-hosted Ubuntu runner one renderer crash
took three and a half minutes to be reported with dumps on, and under 200 ms
with them off. Chromium's own crash handler (crashpad, inside the sandbox)
does not use core dumps.

A page that runs out of memory costs its tab, not the session. The kernel's
OOM killer kills the process with the most resident memory plus
`oom_score_adj` thousandths of the sandbox's memory limit. The Docker runtime
starts every process in the sandbox at `oom_score_adj` -999; Chromium raises
its renderers to 300 and its utility and GPU processes (which it restarts) to
200 itself. Chromium also sets its browser process and zygotes to 0 as each
starts (and the zygote in its own PID namespace writes that 0 to the sandbox's
PID 1, `tini`), so once Chromium is up the agent puts every process other
than renderer, utility and GPU processes back at -999. Every renderer, utility
and GPU process therefore ranks at least a whole memory limit above the
browser process, its zygotes and crash handler, the agent, `tini` and the
display and audio servers, which stay killable only as a last resort.
At Docker's default of 0 the browser process, whose resident memory is mostly
the Chromium binary it maps, ranked right after the renderers at a 384 MiB
limit. The killer can take several victims within milliseconds (it does not
wait for a dying victim whose threads have all exited), and on a GitHub-hosted
runner about one out-of-memory page in ten killed the browser, and with it
the session. Lowering `oom_score_adj` below the value the runtime started a
process at needs `CAP_SYS_RESOURCE`, which the sandbox does not have, so only
the runtime can set the floor; the agent restores it and changes nothing when
the runtime set none. On the host, the
sandbox's renderers stay as easy to kill as before, and its browser and agent
rank below host processes left at 0. On Kubernetes the kubelet sets the value
from the Pod's QoS class: Guaranteed Pods (CPU request equal to the limit)
start at -997 and get the same order, while Burstable Pods, the default with
`OPENBASE_K8S_CPU_REQUEST` below `OPENBASE_SESSION_CPUS`, start between 2
and 999 (from the memory request's share of the node). Where that is above
300, the kernel refuses Chromium's lower renderer value, and the browser ranks
with the renderers by memory alone.

Chromium reads a managed policy from
`/etc/chromium/policies/managed/openbase.json` (`images/browser/policy.json`)
that blocks `file://` URLs. The gateway's and the agent's CDP filter also
refuse `file:` URLs (and `chrome:`, `chrome-untrusted:` and `devtools:`
pages, also behind `view-source:` or `filesystem:`) in every image, so the
headless-shell image, which reads no managed policy, is covered too.
Per-project navigation policies are enforced by the agent; see
[navigation-policies.md](navigation-policies.md).

### Software WebGL

`--enable-unsafe-swiftshader` is what Chromium calls "unsafe" for a reason:
it lets any page run shaders through SwiftShader's JIT compiler on the CPU, a
larger attack surface than a GPU process that refuses WebGL. The compiler runs
in Chromium's GPU process inside the container sandbox above, so an exploit
still has to escape that sandbox and the container. It also changes the
browser's fingerprint: `WEBGL_debug_renderer_info` reports a SwiftShader
renderer, which sites can use to tell a headless or container browser from a
desktop one. Leave it on when pages need WebGL (maps, charts, canvas apps);
turn it off per session with `browserSettings.softwareWebGL: false`, or for
every session with `OPENBASE_BROWSER_SOFTWARE_WEBGL=false`, when the
workload doesn't.

## Resource blocking

`browserSettings.blockResources` (an OpenBase extension; Browserbase has no
such field) takes any of `"image"`, `"font"`, `"media"` and
`"stylesheet"`. The agent then writes a small MV3 extension into the
session's work directory with one static `declarativeNetRequest` rule that
blocks those resource types, and loads it next to the session's own
extensions. Requests are refused inside Chromium, before they reach the
egress proxy or the network. Extensions do not run in browser contexts a
client makes with `Target.createBrowserContext` (Playwright's
`browser.newContext()`, Puppeteer's `createBrowserContext()`), so there the
agent blocks the same types itself: it attaches to each new target in such a
context, pauses only requests of the blocked types with the CDP `Fetch`
domain, and fails them as `BlockedByClient`. Both are covered by a live
conformance case. It is off by default, so sessions behave like
Browserbase's unless a client asks. Other values answer `400`.

Blocking changes what pages see: images report zero size, web fonts fall back
to system fonts, and pages without their stylesheets lay out differently, so
screenshots and visual checks differ. Use it for reading and extraction, not
for flows that depend on layout. The gain is measured in
[benchmarks](benchmarks.md#speed).

## Bandwidth diet

`browserSettings.diet` (an OpenBase extension) is `"off"` (the default),
`"agent"` or `"strict"`. It works in the agent's loopback egress proxy, so
it covers every context, worker and service worker without CDP, and it leaves
Chromium's HTTP cache on.

- **How it sees HTTPS.** At start the agent makes an ECDSA P-256 CA in
  memory and adds its SPKI hash to `--ignore-certificate-errors-spki-list`;
  the key is never written or sent anywhere, and no trust store is changed.
  The image's managed policy sets `CommandLineFlagSecurityWarningsEnabled`
  to false, so headful Chromium shows no "unsupported flag" bar for the
  pin; that bar would take height from the page and break the viewport.
  With the diet off, nothing is intercepted. With a diet on, each CONNECT
  goes one of four ways:
  1. **The page's own site connects directly.** A host on the same site
     (registrable domain, or the same IP literal) as a top-level page the
     session opened is relayed untouched, with Chromium's own TLS, and
     nothing on it is cut. The site is learned from `Page.navigate` and
     `Target.createTarget` before Chromium sees the command, and from any
     top-level navigation the proxy intercepts (a link, a redirect, a
     script, a popup or `window.open`; not a prefetch, a prerender or an
     iframe). Plain-http requests carry no `Sec-Fetch` headers, so a
     plain-http page is first-party only when a CDP command opened it.
  2. **Bot checks and hosts that refused the interceptor** are relayed
     untouched (below).
  3. **Third-party ad and tracker hosts** are refused at CONNECT with
     `403`, before anything is dialed.
  4. **Every other third-party host is intercepted**, because the diet must
     change what it serves. The proxy completes the origin's TLS handshake
     first, verifying it against the image's CA bundle plus
     `proxySettings.caCertificates` (or not, with `ignoreCertificateErrors`),
     then answers Chromium with a leaf for the same host signed by that CA,
     offering the protocol the origin chose (HTTP/2 or HTTP/1.1). WebSockets
     pass through.
- **What origins see on intercepted hosts.** The proxy's connection sends
  the origin the ClientHello Chromium sent the proxy (through uTLS, with the
  extensions reshuffled per connection as Chromium does), and on HTTP/2
  Chromium's SETTINGS, connection window, header order and HEADERS priority
  for each request. The copy comes from the sandbox's own Chromium, so it
  only ever matches the Chromium the image ships; a test compares the two
  handshakes field by field (`TestFingerprintMatchesChromium`). HTTP/1.1
  header order and HPACK indexing are Go's. A ClientHello uTLS cannot copy is
  relayed untouched instead of being replaced by Go's.
- **Hosts it never intercepts.** Bot-check and captcha services (Cloudflare
  challenges, DataDome, PerimeterX, hCaptcha, Arkose, reCAPTCHA) are relayed
  untouched, and an
  intercepted page that answers 403, 429 or 503 teaches the agent its host:
  the page is answered with a redirect to itself on a closed connection, so
  Chromium fetches it again over a tunnel the proxy relays untouched, with its
  own handshake. A host is redirected once; a site that refuses everyone gets
  its refusal back. The diet does not apply on relayed hosts; their bytes are
  still counted, and `diet.passthrough` counts the relayed tunnels.
- **What `agent` blocks.** Prefetches and prerenders (`Sec-Purpose`);
  third-party requests to ad networks and to analytics vendors' tracker
  hostnames (never a whole vendor domain, so a vendor's own app and login
  pages work, and never login or SSO hosts such as `connect.facebook.net`);
  web fonts, video, audio and text tracks (by `Sec-Fetch-Dest`, then
  `Content-Type`), and images larger than 256 KiB: by `Content-Length`, or
  cut after 256 KiB when the length is not given. A request is third-party
  when `Sec-Fetch-Site` says `cross-site`, or, without that header, when its
  `Referer` is on another registrable domain. Only GET loads of images,
  media, tracks and fonts are ever cut by type or size: documents, scripts,
  `fetch`/XHR and POST responses are passed whole. `strict` also blocks every image
  and web manifest. A blocked request gets `403` with
  `X-OpenBase-Diet: <reason>`.
- **Counting.** Every byte the proxy sends to or receives from the network is
  counted at its dial (TLS included), next to `proxyBytes` for upstream
  proxies. The agent reports both, with blocked requests per reason and the
  upstream bytes of cut responses that were never fetched, every 10 seconds
  and at the end. That figure is the `Content-Length` beyond what an origin
  may send per stream before the proxy reads: Chromium's HTTP/2 stream window
  (6 MiB on Chromium 156), which the proxy copies, or 256 KiB on HTTP/1.1. It
  is a lower bound: bytes already in flight are counted as
  carried, and a request blocked before it was sent saves an unknown amount;
  `GET /v1/x/sessions/{id}/bandwidth` returns them.
- **Upstream proxies.** A diet works through `proxies`; the upstream sees the
  same CONNECTs as without one.
- **Costs.** Nothing on the page's own site is cut, so the savings come
  from third-party hosts; some bot defences may still challenge intercepted
  hosts (see the benchmark's breakage row); a top-level page on an ad host
  that the proxy learns of only from its document request (a link click) is
  refused at CONNECT; an origin certificate error is a
  failed handshake in the page, not Chromium's interstitial; TLS client
  certificates are not supported. Pages lose web fonts, video and large
  images, so use it for reading and extraction. Measured savings:
  [benchmarks](benchmarks.md#bandwidth-diet).

## Headless-shell image (experimental)

`images/browser/Dockerfile.headless-shell` builds the same image with
Debian's `chromium-headless-shell` package (same Chromium version) instead of
headful Chromium and Xvfb. The agent sees `OPENBASE_BROWSER_FLAVOR=headless-shell`
from the image and runs every session headless with that binary. That binary
reads no managed policy, so the image relies on the CDP filter's `file:`
guard; the agent checks the guard at start and refuses to run the flavor
without it. It loads no extensions, so a session that asks for
`blockResources` ends at start with a configuration error (exit 64) instead
of running unblocked. It pins the same Chromium build as the default image,
and the freshness check fails if the two differ. It is not
built or shipped by default; see [benchmarks](benchmarks.md#speed) for what it
saves and which suite cases it fails.

## Lifecycle and traffic

| Exit | Meaning |
| --- | --- |
| 0 | SIGTERM or SIGINT. The agent requests `Browser.close`, signals the children and escalates to SIGKILL after five seconds if needed. |
| 64 | Invalid session configuration or an extension download or archive failure. |
| 69 | Display or Chromium startup failed, including the 20-second readiness deadline. |
| 70 | A running browser or display exited unexpectedly. |

For a cgroup OOM, the runtime should check Docker's `OOMKilled` flag. A 32 MiB
session in the integration suite set the flag and reported exit 69 during
browser startup. The higher-level session status belongs to the control plane.

The gateway authenticates the upgrade, opens the agent connection with its
own bearer token and reports the connected client to the session service.
Data messages retain their type and payload, with a 256 MiB read limit on
each hop. Idle time defaults to ten minutes. Incoming data and peer pings
refresh it. The gateway's own keepalive probes check link health independently.
Releasing a session closes current clients with WebSocket status 1001 and
the supplied disconnect reason.

CDP logging correlates command IDs within their CDP session on each client
connection. Browser commands use page index zero. The first page or flattened
session uses one. Unanswered commands carry a zero response time. A slow sink
cannot stall the relay. The default capture budget across a gateway is 160 MiB,
with 64 pending capture events per connection, 1,024 outstanding commands per
connection and 128 completed entries waiting for storage. `Gateway.DroppedLogs`
reports discarded captures or entries when a limit is reached.

## Keeping Chromium current

The pin is `ARG CHROMIUM` (with `ARG SNAPSHOT`) in `images/browser/Dockerfile`.
`scripts/chromium-freshness.sh` compares its major version with the newest
Chrome stable for Linux from Google's
[Version History API](https://versionhistory.googleapis.com/v1/chrome/platforms/linux/channels/stable/versions)
and exits 1 when it is more than `CHROMIUM_MAX_BEHIND` (default 1) majors
behind, 2 when the check itself fails. The `Chromium freshness` workflow runs it
daily (a failure opens or updates the issue "Browser image Chromium is behind
Chrome stable") and on every pull request, where it never blocks a merge.

The same daily run then runs `scripts/chromium-bump.sh`, which reads Debian's
trixie-security package lists for amd64 and arm64 in the snapshot archive
(yesterday's snapshot, which the archive has finished importing) and moves
`CHROMIUM` and `SNAPSHOT` in every browser Dockerfile, and the pin line at
the top of this page, to the newest version present for `chromium`,
`chromium-common` and `chromium-headless-shell` on both architectures. It
never moves the pin backwards, and it writes only versions and timestamps
that match a strict pattern; apt verifies the packages' signatures at build
time. When it moves the pin, the workflow pushes the branch
`chromium-bump/<version>` and opens a pull request that names the version,
the Chrome stable comparison and the tracking issue. A version that already
has a pull request, open or closed, is left alone. A pull request opened by
a workflow does not start the checks by itself: close and reopen it to run
them. If the repository does not allow workflows to open pull requests, the
branch is still pushed and the tracking issue gets a link to open one.
`scripts/chromium-bump-test.sh` checks the script against a fake archive.

Why Debian: its Chromium is open source, loads unpacked extensions, gets
Debian security updates, and every build is signed and archived on
snapshot.debian.org for amd64 and arm64, so an image build is reproducible.
The cost is lag: on 2026-11-25 Chrome stable was 158 while Debian's newest
build (trixie-security and sid) was 156, and on 2026-11-29 it still was
(156.0.8078.114, the image's pin), so the check fails until Debian catches up.
Google's Chrome for Testing would be current but is Google-branded,
amd64-only on Linux and has redistribution terms to review.

## Updating Chromium

1. Select the Debian stable security version and a signed Debian snapshot that
   contains it for amd64 and arm64 (`scripts/chromium-bump.sh` does this and
   edits the files; `CHROMIUM_SNAPSHOT=<timestamp>` picks the snapshot).
   Update `CHROMIUM` and `SNAPSHOT` in the Dockerfile. Refresh the pinned base digests when changing
   the base images. Snapshot dates preserve the dependency versions available
   to APT at build time. [Debian Chromium tracker](https://tracker.debian.org/pkg/chromium)
2. From the repository root, run the commands below on a Docker host. The
   integration suite creates its own network, browser, fixture HTTP server
   and Postgres instance. Its Node clients use the committed Bun lockfile.
3. Check the sandbox output, both extension content scripts, headful and
   headless dimensions, PNG byte counts and supervision exit codes before
   publishing the updated image. Record the tested versions and image size.

```sh
make lint test
make image BROWSER_IMAGE=openbase/browser:b-test
OPENBASE_TEST_BROWSER_IMAGE=openbase/browser:b-test go test -race -count=1 -tags integration -timeout 15m -v ./internal/gateway
docker image ls --filter reference=openbase/browser:b-test
docker image rm openbase/browser:b-test
# The arm64 image builds (under QEMU on an amd64 host) from the same pin:
docker buildx build --platform linux/arm64 -f images/browser/Dockerfile --output type=cacheonly .
```
