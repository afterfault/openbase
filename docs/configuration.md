# Control-plane configuration

`openbase serve` migrates Postgres, reconciles the session network, then opens separate public and internal listeners. `openbase migrate` and the project/key administration commands require only the database connection. `projects create` also reads the default concurrency.

| Variable | Default | Meaning and example |
| --- | --- | --- |
| `OPENBASE_LISTEN_ADDR` | `127.0.0.1:8080` | Bind address for REST and WebSocket upgrades, e.g. `127.0.0.1:8090`. |
| `OPENBASE_INTERNAL_LISTEN_ADDR` | Session bridge gateway, port `8081` | Bind address for authenticated agent downloads, e.g. `172.30.0.1:8081`. Only session containers need to reach it: never publish it on a host port or a public Service (see [Internal listener](#internal-listener)). |
| `OPENBASE_LIVE_ALLOWED_ORIGINS` | Unset | Comma-separated web origins (`https://app.example.com`) whose pages may open the live viewer's WebSocket in addition to the public URL's own origin. An `<iframe>` of `/live/{id}` connects from the public URL and needs no entry; list only custom viewers served elsewhere. Other origins get `403`. |
| `OPENBASE_INTERNAL_URL` | HTTP URL of the internal listener | Address reachable from the browser network, e.g. `http://openbase:8081` in Compose. Sessions keep the URL of the replica that started them, so with several replicas use an address that reaches any live replica (a load-balanced Service), or a dead replica's sessions lose their callbacks (extensions, context saves) after adoption. |
| `OPENBASE_PUBLIC_URL` | `http://127.0.0.1:8080` | Client-visible base URL for REST links, e.g. `https://browser.example.org` behind TLS. Handoff and live-view links use it, so set it to the address the people who open them reach the server at (behind a port mapping or an SSH tunnel, the forwarded address). The live view also accepts browser connections only from this origin and `OPENBASE_LIVE_ALLOWED_ORIGINS`. The server logs a warning at start when this or `OPENBASE_CONNECT_URL` is plain `http`/`ws` on a host other than loopback, since keys would cross the network in the clear. |
| `OPENBASE_CONNECT_URL` | Public URL with `ws` or `wss` scheme | Client-visible CDP base URL, e.g. `wss://browser.example.org`. Stagehand 4 requires this address to be reachable from its browser extension as well as the SDK client. |
| `OPENBASE_OAUTH` | `off` | `on` serves the sign-in that hosted assistants such as Claude connect to `/mcp` with: a person approves the app with a project API key, and the app gets tokens for that project's `/mcp` alone. Needs an `https` `OPENBASE_PUBLIC_URL` without a path (a loopback address may be `http`). See [guides/assistants.md](guides/assistants.md). |
| `OPENBASE_OAUTH_REDIRECTS` | Unset | Comma-separated exact `https` redirect addresses of other hosted clients that may use the sign-in, e.g. `https://chat.example.com/oauth/callback`. Claude's and loopback addresses are always accepted. |
| `OPENBASE_DATABASE_URL` | Required | Postgres DSN, e.g. `postgres://openbase@127.0.0.1/openbase`. Compose uses its private Unix socket, as role `openbase_app`. |
| `OPENBASE_DATABASE_MIGRATE_URL` | Unset | DSN of the role that owns the schema, e.g. `postgres://openbase@127.0.0.1/openbase`. When set, `serve` and `migrate` apply migrations as it and then grant the role of `OPENBASE_DATABASE_URL` (which must be a different, non-superuser role) read and write on every table except the usage ledger, where it may only read and insert: the ledger is then append-only by privilege, which the control plane cannot undo. Unset, the control plane's own role owns the schema; the ledger's triggers refuse updates and deletes, but that role could drop them, and `serve` logs a warning. Compose sets it; Helm and the operator do not yet, so set both variables yourself there for the stronger guarantee. |
| `OPENBASE_SECRET_KEY` | Required, at least 32 bytes | Stable HMAC secret for session signing keys and per-session agent tokens. Generate with `openssl rand -hex 32`. Compose generates and persists it when omitted. |
| `OPENBASE_REGION` | `us-west-2` | Default reported region. Also accepts `us-east-1`, `eu-central-1` and `ap-southeast-1`. |
| `OPENBASE_BROWSER_IMAGE` | `openbase/browser:dev` (compose: `ghcr.io/afterfault/openbase-browser:latest`) | Local Docker image containing Chromium and the agent, e.g. `openbase/browser:release`. Build or pull it before admitting sessions. |
| `OPENBASE_SESSION_NETWORK` | `openbase-sessions` | Dedicated Docker bridge, e.g. `browsers-west`. The driver creates it if missing. Each single-node installation owns one bridge. Each session runs on a bridge of its own named after it (`<name>-<session>`), which the driver creates at start and removes at teardown. |
| `OPENBASE_SESSION_NETWORKS` | `per-session` | `per-session`: every session gets its own bridge, so no session can open a connection to another. `shared`: all sessions share `OPENBASE_SESSION_NETWORK`, for daemons that cannot spare a network per session. With a control plane in a container, `per-session` needs `OPENBASE_INTERNAL_URL` to name the control plane by its network alias, not an IP address. Each session's network takes one of the Docker daemon's address pools, and a stock daemon has about 30, so a host that runs more sessions at once needs more: set `default-address-pools` in `/etc/docker/daemon.json` to a range your network doesn't use, for example `{"base": "10.200.0.0/16", "size": 24}` (256 networks). `OPENBASE_MAX_SESSIONS=auto` counts these networks ([Admission](#admission)). |
| `OPENBASE_SESSION_FIREWALL` | `on` | `on`: a firewall inside each sandbox admits only the control plane to the agent port and lets the sandbox reach only the control plane's internal port, DNS through Docker's resolver, `OPENBASE_EGRESS_ALLOW` (port 53 included) and the public internet (never the Docker gateway, the host's own addresses, private or metadata ranges, IPv6, or other resolvers on UDP or TCP port 53; on Docker's default bridge network, which has no embedded resolver, the resolvers in the sandbox's `/etc/resolv.conf` are reachable on port 53 and no other port). DNS over HTTPS, over TLS (port 853) or on another port is ordinary public traffic and is not refused. It loads as iptables rules, or as the same rules in nftables on a kernel without the iptables owner match (`CONFIG_NETFILTER_XT_MATCH_OWNER`); the kernel options each needs are in [security-model.md](security-model.md#who-can-reach-a-running-browser). The session fails to start if the firewall cannot load. `off`: no in-sandbox firewall (the browser's egress proxy still refuses private destinations). |
| `OPENBASE_OOPIF` | Unset: on for `openbase mcp` in local mode, off elsewhere | `1` (or `0` for not) reads and acts on cross-site (out-of-process) iframes: snapshots inline their content and their elements get frame refs such as `f2e42`. See [out-of-process-iframes.md](out-of-process-iframes.md). |
| `OPENBASE_RUNTIME` | `docker` | Session runtime driver: `docker`, `kubernetes` or `modal`. The `OPENBASE_K8S_*` settings for `kubernetes` are in [kubernetes.md](kubernetes.md), the `OPENBASE_MODAL_*` settings for `modal` in [runtimes/modal.md](runtimes/modal.md). |
| `OPENBASE_DOCKER_RUNTIME` | `runc` | Installed OCI runtime, e.g. `runsc`. |
| `OPENBASE_SECCOMP_PROFILE` | `images/browser/seccomp-chromium.json` in a checkout, `/etc/openbase/seccomp-chromium.json` in the server image | Path to the Docker seccomp JSON for every session, e.g. `/etc/openbase/chromium.json`. |
| `OPENBASE_SANDBOX_DEBUG` | `false` | `true` reports every system call a session's seccomp profile refuses, in its session logs (`OpenBase.sandboxDenied`) and the control plane's log. Docker with `runc` only; other runtimes warn and ignore it. Debugging only. See [sandbox-debugging.md](sandbox-debugging.md). |
| `OPENBASE_SESSION_MEMORY` | `2g` | Hard memory limit per sandbox. Swap is bounded to the same combined limit. Example `768m`. It is a ceiling for one session, not what a session uses: `OPENBASE_MAX_SESSIONS=auto` sizes the host by `OPENBASE_SESSION_WORKING_SET` instead, where it can watch the host's memory. |
| `OPENBASE_SESSION_CPUS` | `2` | CPU quota, including fractional cores, e.g. `1.5`. |
| `OPENBASE_SESSION_PIDS` | `1024` | Maximum tasks per container, e.g. `512`. |
| `OPENBASE_SESSION_SHM` | `1g` | Size of Chromium's private `/dev/shm`, e.g. `256m`. |
| `OPENBASE_SESSION_START_TIMEOUT` | `30s` | Time a browser has to start, from admission until a healthy agent, e.g. `45s`. With the Docker runtime it grows with the host's load: at a 1-minute load average of N times the CPU count (N > 1), a start gets N times this, up to `OPENBASE_SESSION_START_TIMEOUT_MAX`. |
| `OPENBASE_SESSION_START_TIMEOUT_MAX` | 4 × `OPENBASE_SESSION_START_TIMEOUT` | Longest a start may get on a loaded host, or after a start that missed its time, e.g. `2m`. Set it equal to `OPENBASE_SESSION_START_TIMEOUT` for a fixed timeout. |
| `OPENBASE_SESSION_START_ATTEMPTS` | `2` | Sandboxes a create tries, `1` to `10`. When a browser misses its start time, never answers its health check, or exits while starting, the sandbox is removed and a fresh one starts after a short pause (2 s, growing to at most 10 s), with twice the time the attempt before it had, up to `OPENBASE_SESSION_START_TIMEOUT_MAX`; the create fails only when the last attempt does, and its error says how many were made. Forks, function sessions and other failures are not retried. |
| `OPENBASE_SESSION_LABELS` | Unset | Extra Docker labels on every session, warm-pool and function-job container, as comma-separated `key=value` pairs, e.g. `team=search,openbase.test-run=1234-1-integration`. Keys are 1-128 of lowercase letters, digits, `.`, `-` and `_`; values have no commas and at most 256 characters. The driver's own `openbase.*` labels win over an entry with the same key. Find or remove the containers with `docker ps --filter label=KEY=VALUE`. Docker runtime only. |
| `OPENBASE_REPLICA_ID` | Host name | Name of this control-plane replica among those sharing the database; at most 128 characters, no spaces or `:`. Must be unique per live process; a restarted process with the same name takes its sessions back at once. Helm and the operator set the Pod name. |
| `OPENBASE_REPLICA_LEASE` | `10s` | How long a replica may miss heartbeats (sent every lease/5) before another replica adopts its sessions and, if it led, the leader role: a crash is handed off after at most the lease plus lease/5. `1s` to `10m`, e.g. `30s`. See [ARCHITECTURE.md](ARCHITECTURE.md#replicas). |
| `OPENBASE_WARM_POOLS` | Unset (off) | Pools of browsers started ahead of demand: `name:key=value,...;name2:...`, e.g. `fast:size=2,max=6,headless=true;wide:viewport=1920x1080`. Names are 1-32 of `a-z0-9-`, unique. Keys: `size` ready browsers when idle (default `1`); `min` and `max` scaler bounds (default `min` = `size`, `max` = `size`, or `max(4×size, 4)` with a `ratio`; at most 500, `min` ≤ `max`, `size` ≤ `max`); `headless` (`false`); `viewport` `WxH` (`1280x800`, the session default, 100-7680 × 100-4320); `runtimeClass` Kubernetes RuntimeClass of the pool's Pods (installation default); `maxAge` retires an unclaimed browser (`30m`, at least `1m`); `ratio` keeps at least ratio × live sessions and the last minute's claims ready (`0`-`10`, default off); `region` keeps the pool only where `OPENBASE_REGION` equals it. How many browsers a pool keeps, and its ceiling, are in [Warm pool size](#warm-pool-size). When the control plane starts, it removes the ready browsers of a pool no longer listed or started under other settings, and those above what their pool keeps now, before it admits a create. A session takes a browser from the first pool whose viewport, headless mode and egress settings match its own and that it asks nothing a warm browser lacks (extensions, blocked resource types, a context, CA certificates, a custom user agent, locale or timezone); else it starts cold. The leader runs the pools. |
| `OPENBASE_WARM_POOL_SIZE` | Unset; `2` in the compose file and in a stack from `openbase up` | Shorthand for `OPENBASE_WARM_POOLS=default:size=N,ratio=0.25`, e.g. `2`: N browsers ready when idle, growing with demand up to `max(4×N, 4)`. For a fixed pool, set `OPENBASE_WARM_POOLS=default:size=N` instead. Setting both is an error. `0` is no pool: no create takes a warm browser, and browsers left from an earlier size are removed when the control plane starts, before it admits a create. Works with the Docker and Kubernetes runtimes. A claim tells the leader, which starts the replacement in the background, so a create never waits for a refill. A create the pool cannot serve starts cold at once and counts as demand, so a burst larger than the pool grows it. While this replica has cold starts running, refills run alongside them up to the pool's size, and growth past it waits until they end. `openbase up` writes `2` into the stack's `.env`; set the variable in the shell to change it. |
| `OPENBASE_WARM_POOL_PARALLEL` | `2` | Concurrent browser starts per pool while filling it, `1` to `64`, e.g. `4`. |
| `OPENBASE_DISCONNECT_GRACE` | `5s` | Time for a last disconnected client to reconnect before a non-keepAlive session ends, e.g. `10s`. Restart adds 60 seconds. Absolute expiration still applies. |
| `OPENBASE_BLOB_DIR` | `./data/blobs`, `/var/lib/openbase/blobs` in the image | Private filesystem directory for extension archives, contexts, recordings, logs and downloads, each encrypted under its project's key ([encryption-at-rest.md](encryption-at-rest.md)), e.g. `/srv/openbase/blobs`. |
| `OPENBASE_CONTEXT_MAX_BYTES` | `512m` | Largest saved browser profile. A larger profile is not saved and the context keeps its previous version, e.g. `1g`. |
| `OPENBASE_UPLOAD_MAX_BYTES` | `100m` | Largest file accepted by the session uploads API, e.g. `25m`. |
| `OPENBASE_DOWNLOAD_MAX_BYTES` | `500m` | Largest browser download the control plane stores, e.g. `2g`. |
| `OPENBASE_DOWNLOAD_MAX_FILES` | `200` | Most downloads one session may store (1 to 100000). Past it the control plane answers 429 and the browser denies further downloads for that session. |
| `OPENBASE_DOWNLOAD_MAX_SESSION_BYTES` | `2g` | Total download bytes one session may store, with the same 429 and deny once reached. |
| `OPENBASE_BROWSER_SOFTWARE_WEBGL` | `true` | Default for `browserSettings.softwareWebGL`: run Chromium with SwiftShader so pages get WebGL without a GPU. See [Software WebGL](browser-image.md#software-webgl). |
| `OPENBASE_BROWSER_WEBMCP` | `false` | Run every non-stealth session's Chromium with `--enable-features=WebMCP`, so any page can declare tools for agents (`site_tools`, `site_tool_call`). Off, only sites in Chrome's WebMCP origin trial can. See [webmcp.md](webmcp.md). |
| `OPENBASE_EGRESS_PROXY` | `on` | Routes every session's browser traffic through the agent's egress proxy, which refuses loopback, private, link-local (cloud metadata), carrier-grade NAT and other special ranges. `off` gives browsers direct connections and disables `proxies`, `allowedDomains`, `ignoreCertificateErrors` and [navigation policies](navigation-policies.md). |
| `OPENBASE_TRUSTED_PROXIES` | Unset | Comma-separated addresses or CIDR ranges of the reverse proxies in front of the control plane, e.g. `10.0.0.5,172.18.0.0/16`. A request from one of them is taken to come from the address the proxy writes in `OPENBASE_TRUSTED_PROXY_HEADER`; from anywhere else that header is ignored. Home exits rely on it to learn their home's public address, so set it whenever a proxy terminates connections before the control plane. |
| `OPENBASE_TRUSTED_PROXY_HEADER` | `X-Forwarded-For` | The header the trusted proxies set. With `X-Forwarded-For`, the client is the rightmost entry that is not itself a trusted proxy. |
| `OPENBASE_EGRESS_ALLOW` | Unset | Comma-separated CIDR ranges sessions may reach despite the deny list, e.g. `10.20.0.0/16` for an internal staging app. On Docker, when a range holds addresses on `OPENBASE_SESSION_NETWORK` (a container there, not just its gateway), each session is also attached to that network so it can reach them by address and by network alias; its firewall still refuses every other address there except the control plane's internal port. |
| `OPENBASE_KMS_ALLOW` | Unset | Comma-separated CIDR ranges a project's Vault key service may resolve to despite the deny list (loopback, private, link-local and metadata ranges), e.g. `10.40.0.0/16` for a Vault inside your network. Separate from `OPENBASE_EGRESS_ALLOW`: it lets the control plane, not sessions, reach those ranges. See [encryption-at-rest.md](encryption-at-rest.md). |
| `OPENBASE_ALLOW_UNSEALED_BLOBS` | `false` | Serve stored objects that are not encrypted, which installations from before encryption at rest have; each one served is logged. Set it while upgrading such an installation, until those objects have aged out (`OPENBASE_RETENTION_DAYS`). Without it they are refused. See [encryption-at-rest.md](encryption-at-rest.md). |
| `OPENBASE_KMS_ALLOW_HTTP` | `false` | Test only. Lets a project's Vault address use plain `http`. Never set it in production: the Vault token and the data keys would cross the network in the clear. |
| `OPENBASE_BOTAUTH_INSECURE_HTTP` | `false` | Test only. Lets Web Bot Auth sessions also sign plain-`http` requests to IP-literal hosts, for test sites without TLS. Never set it in production: a signature sent in the clear can be reused over `https` until it expires. |
| `OPENBASE_X402_PAYER_URL` | Unset | The operator's x402 payer, an `http(s)` URL: it signs the payment of an x402 request a [mandate](mandates.md#x402) has charged. Unset, no x402 payment is ever approved. |
| `OPENBASE_X402_PAYER_TOKEN` | Unset | Sent to the x402 payer as a bearer token. |
| `OPENBASE_BOTAUTH_DIRECTORY_PROJECT` | Unset | Project ID whose Web Bot Auth key directory is served at `/.well-known/http-message-signatures-directory`, for an installation whose public URL is the Signature-Agent's domain. Every project's directory is also at `/v1/x/botauth/directories/{projectId}`. See [web-bot-auth.md](web-bot-auth.md#host-the-directory). |
| `OPENBASE_PROXY_POOL` | Unset | Comma-separated upstream proxies (`http`, `https` or `socks5` URLs, credentials allowed) used for `proxies: true` and `type: "browserbase"` entries, e.g. `http://user:pass@proxy.internal:3128`. Each session picks one at random. Without a pool those requests return 400. |
| `OPENBASE_STEALTH_GEO_URL` | `https://www.cloudflare.com/cdn-cgi/trace` | Where a stealth session with no locale or time zone asks for its exit address's country before the browser starts, through the session's proxy; `off` skips it. An `http` or `https` URL without credentials, answering in Cloudflare's trace format (`loc=DE`) or with JSON carrying `country_code` and optionally `timezone`. See [stealth.md](stealth.md#exit-lookup). |
| `OPENBASE_ADMIN_KEY` | Unset | Enables the operator API under `/v1/x/admin` (projects, concurrency, API keys), see [admin-api.md](admin-api.md). At least 32 bytes, e.g. `openssl rand -hex 32`. |
| `OPENBASE_SAFE_ACTIONS_MINIMUM` | Unset (sessions choose their own holds) | The [minimum hold policy](safe-actions.md#project-minimum) of every project without its own, as JSON: `{"mode":"hold"}` makes every session hold state-changing requests; `{"mode":"off"}` holds nothing itself but refuses sessions that let the agent approve over MCP or on timeout. Fields: `mode` (required), `rules`, `allowMcpApprove`, `allowOnTimeoutApprove`; an unknown field stops the server at start. The project API key cannot change it. In Helm, set it with `extraEnv`. |
| `OPENBASE_OTEL_ENDPOINT` | Unset (off) | OTLP/HTTP collector base URL for traces, metrics and logs, e.g. `http://otel-collector:4318`. The other `OPENBASE_OTEL_*` settings (headers, service name, sampling, resource attributes, signals, interval) are in [telemetry.md](telemetry.md). |
| `OPENBASE_OBSERVE_MAX_BYTES` | `256m` | Recording, console and network data one session may store, e.g. `1g`. Must be at least 4/3 of `OPENBASE_RESOURCE_MAP_MAX_BYTES` plus `16m`. See [observability.md](observability.md). |
| `OPENBASE_EVENT_STREAMS_PER_SESSION` | `50` | Activity streams (SSE and WebSocket) that can be open at once for one session on each server; past it a new stream gets `429`. `0` is no limit. See [embed.md](embed.md). |
| `OPENBASE_EVENT_STREAMS_PER_TOKEN` | `10` | The same for one embed or live token. |
| `OPENBASE_RETENTION_DAYS` | `30` | Days after a session ends before its recording, logs and downloads are removed; `0` keeps them, e.g. `7`. |
| `OPENBASE_RESOURCE_MAP_MAX_BYTES` | `64m` | Largest total of response bodies in one resource map, `1m` to `1g`, e.g. `256m`. Also caps what a record-mode session stores. See [deterministic-runs.md](deterministic-runs.md). |
| `OPENBASE_RESOURCE_MAP_PROJECT_MAX_COUNT` | `100` | Resource maps one project may keep, `1` to `100000`, e.g. `500`. |
| `OPENBASE_RESOURCE_MAP_PROJECT_MAX_BYTES` | `2g` | Total size of one project's resource maps, at least `OPENBASE_RESOURCE_MAP_MAX_BYTES`, e.g. `10g`. |
| `OPENBASE_CRASH_REPORTS_KEEP` | `100` | Crash reports kept per project, newest first, `1` to `100000`, e.g. `500`. See [observability.md](observability.md#crash-reports). |
| `OPENBASE_FFMPEG` | `ffmpeg` | ffmpeg binary used to render recorded sessions to video and MP4 downloads; the server image includes it, e.g. `/usr/bin/ffmpeg`. |
| `OPENBASE_FUNCTIONS_ENABLED` | Unset: on only under a sandboxing `OPENBASE_DOCKER_RUNTIME` (`runsc`, `kata`) | `true` enables Functions under any Docker runtime (a warning is logged under `runc`), `false` disables them. See [functions.md](functions.md#isolation-and-limits). |
| `OPENBASE_FUNCTION_CONCURRENCY` | `4` | Builds and invocations running at once on this server, 1 to 256. |
| `OPENBASE_FUNCTION_PROJECT_CONCURRENCY` | `2` | Builds and invocations running at once per project on this server. |
| `OPENBASE_FUNCTION_QUEUE_MAX` | `50` | Deploys and invocations per project that may wait for a slot; more answer `429`. |
| `OPENBASE_COMPILE_REPAIR_COMMAND` | unset | Program that repairs a step of a compiled function for runs with `repair=command`, as an absolute path or a name on `PATH`, e.g. `claude`. It gets the problem on standard input and prints a JSON answer. See [compile.md](compile.md#repair-one-step). |
| `OPENBASE_COMPILE_REPAIR_ARGS` | none | Arguments for `OPENBASE_COMPILE_REPAIR_COMMAND`, split on spaces, e.g. `-p --model opus`. |
| `OPENBASE_COMPILE_REPAIR_ENV` | none | Names of server environment variables `OPENBASE_COMPILE_REPAIR_COMMAND` also gets, separated by commas or spaces; it otherwise gets only `PATH`, `HOME` and the like. |
| `OPENBASE_COMPILE_REPAIR_PROJECTS` | none | Project ids whose runs may use `OPENBASE_COMPILE_REPAIR_COMMAND`, separated by commas or spaces; `*` allows every project. |
| `OPENBASE_COMPILE_REPAIR_CONCURRENCY` | `2` | How many repair commands run at once, 1 to 64. |
| `OPENBASE_FUNCTION_QUEUE_TIMEOUT` | `5m` | Longest wait for a slot before the work fails with `TIMED_OUT`. |
| `OPENBASE_FUNCTION_LEASE` | `60s` | Lease on running function work (at least `3s`); other servers fail the work of a server that stopped renewing it for this long. |
| `OPENBASE_WEBHOOK_MAX_ENDPOINTS` | `20` | Webhook endpoints per project, 1 to 1000. |
| `OPENBASE_WEBHOOK_WORKERS` | `16` | Concurrent webhook senders on this server. |
| `OPENBASE_WEBHOOK_ENDPOINT_CONCURRENCY` | `2` | Deliveries in flight per endpoint, 1 to 64. |
| `OPENBASE_WEBHOOK_PROJECT_CONCURRENCY` | `8` | Deliveries in flight per project, 1 to 256. |
| `OPENBASE_WEBHOOK_LOG_RETENTION` | `720h` | How long delivered and failed deliveries stay in the log. |
| `OPENBASE_DEFAULT_CONCURRENCY` | `25` | Maximum live sessions for a newly created project, e.g. `4`. |
| `OPENBASE_SEARCH_URL` | Unset (compose and `openbase up`: `http://searxng:8080`) | Base URL of the SearXNG instance behind `POST /v1/search`, e.g. `http://searxng:8080`. Compose runs one by default; an empty value turns search off. Hosted providers and engine health are in [search.md](search.md). |
| `OPENBASE_SEARCH_PLAN` | `auto` | When `POST /v1/search` splits a long question into short keyword queries and merges their results: `auto` (long multi-part questions on the built-in engines), `off` (every query as sent) or `always` (every query that splits, on any backend). See [search.md](search.md#multi-part-questions). |
| `OPENBASE_MAX_SESSIONS` | `auto`; `50` in the Helm chart and the operator | Maximum live (pending or running) sessions across the whole deployment, counted over every replica. A create over it is answered `429` with `Retry-After` at once, and a message such as `capacity: all 16 sessions in use, retry in 5 s`, instead of waiting for a browser the hosts cannot start. `auto` derives it from the Docker host when the control plane starts, by the rules in [Admission](#admission) (9 on an 8-CPU, 8 GiB host with the defaults). The Kubernetes runtime has no single host, so `auto` there means no cap: set it to what the session nodes hold. `0` is no cap. A number is used as set, with no memory guard. See [slo.md](slo.md#admission-and-capacity). |
| `OPENBASE_MAX_STARTING` | `auto`; `10` in the Helm chart and the operator | Maximum sessions starting (pending) at once across the deployment. A create over it is answered `429` at once with `capacity: N starting, retry in X s`, so a burst larger than the host can start is told to retry instead of waiting out the start timeout. A session a warm pool serves starts no browser, so it neither waits for nor holds a start slot. A create the cap refuses is admitted for a pool only when a pool whose settings match it (the rule a claim uses) has more ready browsers than creates already admitted for it this way; every other create over the cap gets the `429` at once. If its browser then goes to another create, it waits up to 5 s for a start slot, then is refused with the same `429` and `Retry-After` (a retry with the same idempotency key is a new create). Every cold start holds a start slot, including the cold retry of a session whose warm browser failed to start. A [live fork](live-fork.md#waiting-for-a-start-slot) that needs a cold start waits for a slot instead, up to its `waitSec`. Pool refills are not sessions; `OPENBASE_WARM_POOL_PARALLEL` limits them. `auto` is half the Docker host's CPUs, at least 2 and at most `OPENBASE_MAX_SESSIONS`; with the Kubernetes runtime it means no cap. `0` is no cap. |
| `OPENBASE_SESSION_WORKING_SET` | `768m` | Memory a session is expected to use, which `OPENBASE_MAX_SESSIONS=auto` sizes the host by and the memory guard counts each start at, never more than `OPENBASE_SESSION_MEMORY`. A session on a small page uses about 225 MiB and one on a heavy page about 650 MiB ([benchmarks.md](benchmarks.md#memory-and-scale)); raise it if your sessions use more. Same forms as `OPENBASE_SESSION_MEMORY`, e.g. `1g`. |
| `OPENBASE_HOST_MEMORY_FLOOR` | `auto` | The memory guard of `OPENBASE_MAX_SESSIONS=auto`: a create is admitted only while the session host's available memory (`MemAvailable`), less `OPENBASE_SESSION_WORKING_SET` for it and for each start the host does not show yet, stays at or above it; otherwise it is answered `429` with `Retry-After` and `capacity: the session host is low on memory, retry in N s`. Refills of the warm pools obey the same rule ([Admission](#admission)). Running sessions are not touched. `auto` is the larger of 10% of the host's memory and 512 MiB (about 800 MiB on an 8 GiB host); a byte size sets it, e.g. `1g`. Off with a number for `OPENBASE_MAX_SESSIONS`, and where the control plane cannot read the session host's memory ([Admission](#admission)). |
| `OPENBASE_CAPACITY_RETRY_AFTER` | `5s` | `Retry-After` on a `429` for project or deployment capacity, rounded up to whole seconds; `1s` to `10m`. |
| `OPENBASE_INBOX_SMTP_ADDR` | Unset (compose: `0.0.0.0:2525`) | Enables the test inbox: a catch-all SMTP sink on this `host:port` that accepts mail for inboxes created through `POST /v1/x/inboxes`, so agents can finish signup and email-verification flows, e.g. `127.0.0.1:2525`. Plain SMTP without TLS or AUTH, and it never relays: mail to any other address is refused. Expose it only to the apps under test. |
| `OPENBASE_INBOX_DOMAIN` | `inbox.openbase.test` | Domain of every inbox address; the app under test must deliver this domain's mail to the SMTP listener (configure its SMTP host directly, no DNS is needed), e.g. `mail.test.example.org`. |
| `OPENBASE_INBOX_MAX_BYTES` | `2m` | Largest message the inbox accepts; larger ones are refused with SMTP `552`, e.g. `10m`. Text and HTML bodies are each stored up to 1 MiB. |
| `OPENBASE_BOOTSTRAP_API_KEY` | Unset | Installs this exact key for the default project on startup. Supply a privately generated value, e.g. the output of `openssl rand -hex 32`. |
| `OPENBASE_LOG_LEVEL` | `info` | Structured server logging level, e.g. `debug`, `warn` or `error`. |
| `OPENBASE_PORT` | `8080` | Compose host port on loopback, e.g. `18080`. |
| `OPENBASE_SMTP_PORT` | `2525` | Compose host port on loopback for the test inbox's SMTP listener, e.g. `12525`. |
| `OPENBASE_TEST_BROWSER_IMAGE` | Configured browser image | Integration-only image selection, e.g. `openbase/browser:control-a-test`. |

## Admission

`OPENBASE_MAX_SESSIONS=auto` on the Docker runtime is the fewest of three rules, worked out when the control plane starts;
the log line `session admission` gives the result, the values it used and the rule that bound it (`bound=memory`,
`cpu` or `networks`):

- **Memory:** 90% of the Docker host's memory at `OPENBASE_SESSION_WORKING_SET` per session (at most
  `OPENBASE_SESSION_MEMORY`), rounded down.
- **CPU:** four times the host's CPUs divided by `OPENBASE_SESSION_CPUS`.
- **Networks** (per-session networks only): the networks the Docker daemon's address pools can still allocate,
  counting the ones this installation's sessions hold, less one per browser of each warm pool's `size`. A claim hands
  its warm browser's network to the session, and a pool grows past its `size` only into networks still free (see
  [Warm pool size](#warm-pool-size)). The daemon reports its pools only when `daemon.json` sets them; otherwise
  Docker's defaults are assumed (31 networks) and the log line says so.

On an 8-CPU, 8 GiB host with the defaults (working set 768 MiB, 2 CPUs per session, the compose stack's pool of 2):

| Rule | Arithmetic | Sessions |
| --- | --- | --- |
| Memory | 0.9 × 7.77 GiB (what the kernel reports of 8 GiB) / 768 MiB = 9.32 | 9 |
| CPU | 4 × 8 CPUs / 2 | 16 |
| Networks, stock daemon | 31 networks, less 4 the stack holds (`docker0`, the compose stack's backend and search networks, the session network), less 2 for the pool (`size` 2) | 25 |
| **auto** | fewest | **9, bound by memory** |

The same host counted at the 2 GiB limit holds 3. A working set is what a session is expected to use, not a ceiling,
so this overcommits memory, and auto sizes by it only with the Docker runtime and only where the control plane can
read the session host's available memory: the Docker daemon is on a local socket and its host's memory is the
control plane's own (the compose stack, `openbase up`). Any other runtime that reports a host keeps sizing by
`OPENBASE_SESSION_MEMORY`. Where the control plane cannot read it (a Docker daemon reached over TCP or SSH, one on
another machine, a host without `/proc/meminfo`), the log says so in one line and auto counts each session at
`OPENBASE_SESSION_MEMORY`, with no guard.

The memory guard applies where auto sizes by the working set. Admission counts the starts the host's available memory
does not show yet: sessions admitted and not yet running, and warm browsers starting (a running session is already
in the host's reading). A create is admitted only while the available memory, less `OPENBASE_SESSION_WORKING_SET` for each of those
and for the create itself, stays at or above `OPENBASE_HOST_MEMORY_FLOOR`; this is decided under the admission lock,
so a burst cannot pass on one reading. Otherwise the create gets `429` with `Retry-After` and `capacity: the session
host is low on memory`. Warm-pool refills start only as many browsers as the same rule leaves room for. A cold start,
first or retried, does not begin while the available memory is under the floor: it waits up to 5 s for the host to
recover, then the create gets the same `429`. The guard stops new starts when the host is low; it cannot stop sessions
that are already running from growing. A host whose sessions each use more than the working set should raise
`OPENBASE_SESSION_WORKING_SET` or set `OPENBASE_MAX_SESSIONS`.

When upgrading from a release without these rules, drain the replicas before the new version starts: a replica of the
older version that adopts a session admitted for a warm pool starts it without a start slot.

To lift the network bound, give the daemon more address pools in `/etc/docker/daemon.json` and restart Docker:

```json
{"default-address-pools": [{"base": "10.200.0.0/16", "size": 24}]}
```

That is 256 networks; pick a range your network does not use. `OPENBASE_SESSION_NETWORKS=shared` removes the bound,
at the cost of isolation between sessions. A session's network is removed a moment after the session ends, so a
create right after a burst of releases may find the pools full: it waits up to 15 s for those removals before it fails.

### Warm pool size

Every 2 seconds, and after each claim, the leader keeps each pool at `desired` ready browsers:
`desired = max(size, ⌈ratio × live sessions⌉, claims and misses in the last minute)`, kept within `min` and `max`
(without a `ratio`, `desired` is `size`). Browsers above `desired` are removed at the next check; a refill starts at most
`OPENBASE_WARM_POOL_PARALLEL` browsers per pool at a time, and only as many as the memory guard leaves room for. The
ceiling is `max`: with `OPENBASE_WARM_POOL_SIZE=N` it is `max(4×N, 4)`, so a pool of 2 can hold 8 browsers after a
burst, about 1.8 GiB at 225 MiB per idle browser. It shrinks back once the burst's claims are a minute old, to
`size` or `⌈ratio × live sessions⌉`, whichever is larger. Ready browsers left by an earlier, larger setting are retired
when the control plane starts, before it serves a create. Each warm browser also holds a network: auto reserves one
per browser of a pool's `size` (see the networks rule above), and a pool grows past its `size` only while the Docker
daemon has a session network free. A refill that finds none is skipped and tried again at a later check; the log says
so once per pause. With no pool configured, browsers an earlier configuration left starting or half claimed are
removed once they are found, and the pool manager then stops.

## Command-line clients

`openbase mcp` (the stdio bridge, see [mcp.md](mcp.md)), `openbase tunnel PORT`, `openbase login` and `openbase contexts` talk to a running server and read only these:

| Variable | Default | Meaning and example |
| --- | --- | --- |
| `OPENBASE_URL` | The URL `openbase up` saved, else `http://127.0.0.1:8080` | The server's public base URL, e.g. `https://browser.example.org`. |
| `OPENBASE_API_KEY` | The key `openbase up` saved | A project API key; tunnels, MCP sessions and contexts belong to its project. |
| `OPENBASE_OPEN_LINKS` | on | `off` (or `0`): `openbase mcp` does not open `handoff` and `account_connect` links in this machine's default browser. It opens them only on a machine with a screen. |
| `OPENBASE_MODE` | `auto` | Where `openbase mcp` runs tools: `local` (a browser on this machine), `remote` (the server) or `auto` (local, plus the server for server-only tools; the server on a Linux box with no display whose server answers on loopback). See [local-mode.md](local-mode.md). |
| `OPENBASE_FALLBACK` | `local` | Remote mode: `local` serves the page tools on this machine's browser while the server does not answer, `off` does not. See [mcp.md](mcp.md#when-the-server-stops-answering). |
| `OPENBASE_CHROME` | Chrome, Chromium, Edge, then `openbase browser install`'s | Local mode: an absolute path to the browser to run. |
| `OPENBASE_LOCAL_HEADED` | `false` | Local mode: `true` shows the browser window. |
| `OPENBASE_LOCAL_PROFILE` | `default` | Local mode: which browser and profile directory, e.g. `work`. |
| `OPENBASE_LOCAL_LOGIN` | none | Local mode, `openbase mcp`: the [saved login](local-mode.md#saved-logins) every session of the connection starts with and writes its cookies and localStorage back to, so logins outlast the connection. A lowercase name such as `work`; `openbase connect CLIENT --local --login NAME` writes it into the entry, and `session_create login` overrides it per session. |
| `OPENBASE_LOCAL_FILES` | `false` | Local mode, `openbase mcp`: `true` lets the tools open [local files](local-mode.md#local-files) (`file:` URLs). |
| `OPENBASE_LOCAL_DIR` | `~/.openbase/local` | Local mode: the daemon's socket and log, browser profiles and saved screenshots. |
| `OPENBASE_HOME` | `~/.openbase` | Where `openbase up` keeps `credentials.json` (mode 0600) and each local stack's compose files under `stacks/NAME/`. |

`openbase up` saves the URL and key of the stack it started. The variables
above win over the saved values, and a saved key is used only for the URL it
was saved with, so pointing `OPENBASE_URL` at another server never sends it the
local key.

## Session container environment

The Docker driver supplies these values to the session image. The operator configures them through the sessions API and the control plane.

| Variable | Source | Meaning and example |
| --- | --- | --- |
| `OPENBASE_SESSION_ID` | Assigned UUID | Identity of this session, e.g. `9f37e706-6d19-480e-a392-bae9b1c54cfc`. |
| `OPENBASE_AGENT_TOKEN` | HMAC of the session ID | Hex bearer token for this agent's private requests. |
| `OPENBASE_CONTROL_URL` | `OPENBASE_INTERNAL_URL` | Base URL for the control plane, e.g. `http://openbase:8081`. |
| `OPENBASE_SESSION_CONFIG` | Validated create request | JSON launch settings, e.g. `{"viewport":{"width":1280,"height":800}}`. Attached extensions carry private download URLs. |

Clients authenticate REST requests with `X-BB-API-Key` or `Authorization: Bearer`. Use `openbase projects create --name NAME` and `openbase keys create --project ID --name NAME` to provision new credentials. The latter writes the plaintext key once. Keep the signing secret, Postgres data and blob volume across restarts.

## Internal listener

The control plane serves two listeners. The public one (`OPENBASE_LISTEN_ADDR`)
carries the API, the CDP gateway and the live viewer. The internal one
(`OPENBASE_INTERNAL_LISTEN_ADDR`, port `8081`) carries agent-to-control-plane
calls (extensions, saved contexts, finished downloads, recording and
observation data, proxy usage, tunnels);
every request carries the per-session agent token. It must only be reachable
from session containers. What each install does (checked 2026-11-25):

| Install | Bind | Exposure |
| --- | --- | --- |
| Binary | Session bridge gateway IP (default) | Reachable from the host and the session bridge only. |
| Compose | `0.0.0.0:8081` inside the container | Not in `ports:`; only the `backend` (internal) and `sessions` networks reach it. `scripts/conformance-local.sh` refuses a compose file that publishes it. |
| Helm | `0.0.0.0:8081` in the Pod | `<release>-internal` Service, always `ClusterIP` whatever `service.type` is (checked by `make helm-check`); the Ingress routes only the `http` port; with `networkPolicy.enabled` (default) port 8081 admits only this installation's session Pods. |
| Operator | `0.0.0.0:8081` in the Pod | Same objects as Helm; the NetworkPolicy is always created (unit-tested in `internal/operator`). |

With `networkPolicy.enabled=false` or a CNI that does not enforce
NetworkPolicy, any Pod in the cluster can reach port 8081; the agent token
still authenticates every request, but keep the policy on.
