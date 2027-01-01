# Security model

This page is for a security review of an OpenBase installation. It answers
one question: when an agent's browser signs in to a customer's account and the
page shows their name, address and order history, who else can see that
page, reach that browser, or read what was kept of it?

The short answer:

- **Only the session's own client drives the browser.** It holds the
  session's connect URL. Nobody else on the machine, the network or the
  internet can open a connection to the browser.
- **What is stored is masked and encrypted.** Recordings and screenshots
  have their form fields painted over (or are not stored at all, at the
  `strict` setting), logs hold no cookies, credentials, typed text or bodies,
  and every stored object is encrypted under its project's own key.
- **Nothing of a session survives it** inside the sandbox. A warm sandbox is
  used for one session and then destroyed.
- **The operator of the installation is trusted.** Whoever runs the host
  can see a running browser and can read stored data; a project can make
  that depend on its own Vault key.

The rest of this page is the detail behind each line, and the tests that
check it.

## The pieces

| Piece | What it holds |
| --- | --- |
| Control plane | The API, the CDP gateway, the live viewer. Holds `OPENBASE_SECRET_KEY`. |
| Postgres | Projects, sessions, API key hashes, wrapped data keys, metadata. |
| Blob storage | Saved contexts, recordings, logs, screenshots, downloads, extensions, functions: all encrypted. |
| Sandbox | One container (or Pod, or Modal Sandbox) per session: Chromium and the session agent. |

## Who can reach a running browser

| Who | Can they reach it? | Why not |
| --- | --- | --- |
| The session's client | Yes, with the connect URL | The URL carries the session's signing key, checked on every connection. |
| Another session, of any project, on the same host | No | On Docker, each session runs on a network of its own and a firewall inside each sandbox admits only the control plane to the agent port. When `OPENBASE_EGRESS_ALLOW` opens a container on the session network, sessions are also attached to that network, where the same firewall refuses every address that is not allowed, other than the control plane's internal port, and admits nothing. On every runtime, Chromium's CDP port listens on loopback inside the sandbox and the agent needs a per-session token. |
| Another process on the host | No | Sandboxes publish no ports on the host. Reaching a sandbox from the host takes access to Docker itself, which is the operator's. |
| Something on the internet | No | Only the control plane is exposed; it checks the signing key or the API key on every request. |
| A page the browser opens | Only the public internet | The browser's egress proxy refuses loopback, private, link-local and metadata ranges, and DNS rebinding. On Docker, the sandbox's firewall also refuses the Docker gateway, the host's addresses, private and metadata ranges, IPv6, and DNS on port 53 outside Docker's resolver and `OPENBASE_EGRESS_ALLOW`, so other sandboxes and the database are out of reach even outside the browser. |
| Someone with a leaked link | See [leaked links](#leaked-links) | |

On Kubernetes the same holds through a NetworkPolicy that admits only the
control plane to a session Pod, and blocks private ranges, the API server and
other Pods for its egress. On Modal, the agent's tunnel accepts only the
configured inbound ranges and still needs the session token.

Settings: `OPENBASE_SESSION_NETWORKS` (`per-session` by default) and
`OPENBASE_SESSION_FIREWALL` (`on` by default), in
[configuration](configuration.md). A session does not start if its firewall
cannot load.

The firewall is netfilter in the kernel the sandboxes run on, and both of its
forms load through nf_tables (`CONFIG_NF_TABLES`). On a kernel with the
iptables compatibility layer and owner match (`CONFIG_NFT_COMPAT`,
`CONFIG_NETFILTER_XT_MATCH_OWNER`), which common distribution kernels have,
it loads as iptables rules. A kernel built without them, as many microVM
guest kernels are, gets the same rules as one native nftables ruleset
instead; that needs `CONFIG_NF_TABLES_IPV4`, `CONFIG_NF_TABLES_IPV6`,
`CONFIG_NFT_CT` and `CONFIG_NFT_REJECT`, built in or loadable. Both forms are
made from one list of rules, so they allow and refuse the same things. In
both, port 53 (UDP and TCP) is accepted for root (as Docker's embedded
resolver forwards) and for destinations inside `OPENBASE_EGRESS_ALLOW`; every
other query to port 53 is refused. On Docker's default bridge network, which
has no embedded resolver, the sandbox's own processes query the resolvers in
its `/etc/resolv.conf` directly, so those (the first three IPv4 ones, as the
C library reads them) are reachable on port 53 and on no other port, a
private one included. DNS over HTTPS, over TLS (port 853) or on another port
is ordinary public traffic and is not refused. When neither form loads, the
session fails to start with an error that names these kernel options and
what each tool reported; the firewall is never loaded in part or left out.

### Leaked links

| Link | What it can do | How long | How to end it |
| --- | --- | --- | --- |
| Connect URL | Drive the browser over CDP | Until the session ends | Release the session. |
| Live view, control (`debuggerUrl`, `debuggerFullscreenUrl`) | Watch and send input; no scripts, cookies, storage or downloads | Opens a view for 15 minutes after it was issued | `POST /v1/x/sessions/{id}/links/revoke` |
| Live view, watch (`/debug?access=view`) | Watch only | 15 minutes | Same |
| MCP `live_view` control link | Watch and send input during the agent's turn, but never act as the person: it cannot take control as a person, answer passkey requests, finish or cancel a connected account's sign-in, or approve a held action the agent's own `decide_action` could not; while a person holds control it only watches | 15 minutes | Same |
| Recording segments and MP4 downloads | Fetch that session's media | One hour | Same |
| Handoff links | Let a person finish one step. One an MCP tool made approves held actions only with a project API key, unless the session has `mcpApprove`: the agent has the link too | At most one hour | Same |

### Assistants that signed in

With `OPENBASE_OAUTH=on` (off by default) a hosted assistant can connect to
`/mcp` without holding an API key ([guide](guides/assistants.md)). It is an
OAuth 2.1 authorization code flow with PKCE (S256 only):

- A person approves on a page of this server by entering a project API key.
  The page sets no cookie, runs no script and cannot be framed, so another
  site cannot submit it or trick a click out of a signed-in person. The key
  is checked and not kept, and the app never receives it.
- Access is sent only to Claude's redirect address, a loopback address or
  one the operator listed in `OPENBASE_OAUTH_REDIRECTS`. Anyone may register
  an app, but one with any other address is refused. Registrations are
  signed into the client ID and not stored.
- Codes last one minute and work once. Access tokens last an hour. Refresh
  tokens last 30 days and are replaced at each use; using a replaced one
  more than a minute later, or a code twice, ends the grant. Only SHA-256
  digests are stored.
- An access token opens `/mcp` for the project of the key that approved it.
  The REST API, the CDP gateway and the admin API refuse it.
- `openbase assistants revoke`, or deleting the approving key, ends the
  access. Revoking also releases the browsers the assistant started, and so
  does a replay that ends the grant.

Within `/mcp` the assistant can do what a client with the project's key can,
including using every saved context in the project. Give it its own project.

### The live view in an MCP client

A client that draws MCP Apps views shows the session inside the
conversation ([MCP](mcp.md#live-view-in-the-conversation)). The view has
no link and no network access: it calls app-only MCP tools through the
client, on the MCP connection's API key. Watching gives nothing the
connection's `screenshot` does not, and a person's private tabs are left
out. Acting as the person (taking or giving back control, input while they
hold it, which follows a person's [tab ownership](tab-ownership.md) rules,
and pointing at elements) also needs the view's grant, an HMAC of the MCP
connection's id and an expiry 24 hours ahead. It travels only in result
metadata, which the client gives the view and not the model, so a client
that let the model call app-only tools still could not act as the person
with it. The view cannot approve or reject held actions or answer passkey
requests.

A link works for its own session only, and editing it (say, turning a watch
link into a control link) makes it invalid. None of them carries the session's
signing key. Revoking closes open views at once. `POST /v1/x/links/revoke`
revokes the links of every session in the project in one call. See
[observability](observability.md#live-view).

## What is kept, and what is not

The [privacy setting](privacy.md) decides what OpenBase stores of what a
session saw. It is set per project, and a session can make it stricter.

| | `standard` (default) | `strict` |
| --- | --- | --- |
| DOM recording | Form values masked | None |
| Screencast frames and stored screenshots | Every form field painted over; frames that cannot be masked are dropped | None |
| CDP log | Method, target, timing; parameters only of known commands, URLs without query or user info. Never cookies, `Authorization`, typed text, bodies or page content. | Same |
| Network log | URL, method, status, size, timing. Never headers or bodies. | Same |
| Stored response bodies | Never for a session on a saved context | Never |
| `perf_trace` HAR | Transfer headers only (type, size, caching, CORS); no request bodies | Timings only: no headers or query |
| MCP steps | Typed and chosen values, and field values in page text, kept as their length only | Same |

Text a page shows outside form fields (a name in a heading, an address in a
table) appears in a `standard` recording. Use `strict` for sessions on
pages like these.

Stored data stays for `OPENBASE_RETENTION_DAYS` (30 by default) and is
then removed.

## Encryption at rest

Every stored object is encrypted with AES-256-GCM under a data key that
belongs to one project. Data keys are stored wrapped by the installation's
local key or by the project's own key in Vault transit. Deleting a project
destroys its data keys first, so no copy of its data, in storage or in a
storage backup, can be opened afterwards. With a Vault key, the customer can
revoke access to their project's data at any time. Details:
[encryption at rest](encryption-at-rest.md).

Database rows are not encrypted by OpenBase; use the database's own
encryption at rest.

## Nothing survives a session

- The sandbox's root filesystem is read-only. The browser profile, the
  downloads and every scratch file live in memory (`tmpfs`) and go with the
  container.
- At the end of a session its container and, with per-session networks, its
  network are removed.
- A warm-pool sandbox is started ahead of time, claimed by exactly one
  session, and removed when that session ends; the pool starts a fresh one.
  The next session never gets a sandbox someone else used.
- What a project chooses to keep (a saved context, a recording, logs,
  downloads) is written to blob storage, encrypted, during the session or
  at its end.

## What an operator can and cannot see

The operator runs the host, the database and the control plane. OpenBase
treats them as trusted.

| An operator **can** | An operator **cannot** |
| --- | --- |
| Watch a running browser, through Docker or the host | Read a masked form value from a stored recording or screenshot: it was never stored |
| Read stored data, since the control plane can decrypt it | Read cookies, credentials, typed text or bodies from logs: they were never written |
| Read database rows | Read a project's stored data once that project's Vault key has revoked access (within five minutes) |
| | Read a deleted project's data, from storage or a storage backup |
| Use a project's Vault token while it is valid: it is stored encrypted under the installation's key | Read an API key: keys are stored as hashes |

The right-hand column holds for OpenBase as shipped. An operator who changes
the control plane's code, or copies data keys while they had access, is
outside it; so give a project's Vault token a policy that allows only
encrypt and decrypt on that project's key.

The single-node Docker runtime controls Docker through its socket, which is
root on that host. Run OpenBase on a host dedicated to it.

## What each runtime guarantees

| Runtime | Kernel | Fit |
| --- | --- | --- |
| Docker with `runc` (default) | Shared with the host. A kernel bug reachable from inside the sandbox reaches the host and every other session. | One team's own sessions on its own host. |
| Docker with gVisor (`OPENBASE_DOCKER_RUNTIME=runsc`) | A user-space kernel per sandbox; the host kernel sees only gVisor's narrow set of calls. | Sessions of different customers on one host. |
| Kubernetes | gVisor by default in the Helm chart ([kubernetes](kubernetes.md#gvisor)); otherwise the node's kernel is shared. | Multi-tenant clusters, with gVisor or a microVM RuntimeClass (Kata Containers, Firecracker). |
| Modal | Modal's own sandbox isolation ([Modal](runtimes/modal.md)). | Hosted capacity without running nodes. |

On Docker and Kubernetes, every sandbox also runs as a non-root user with
all capabilities dropped, no privilege escalation, a read-only root
filesystem and a seccomp profile, with limits on memory and CPU.

**For hosted, multi-tenant use, run sessions under gVisor or in microVMs.**
Containers on a shared kernel are a strong boundary against a page or a
browser bug, and a weak one against a kernel exploit.

## Passkeys

A session created with `browserSettings.passkeys` relays its pages' passkey
requests to the person holding control, one approval per request, and
refuses them while the agent holds control. While a person holds control,
CDP clients and the agent's `live_view` link may only watch: the gateway
lets through an allowlist of reading and bookkeeping commands and refuses
everything else with `human_in_control`. The limits, including what a CDP
client of the session can set up during the agent's turn, are in
[passkeys](passkeys.md#security).

## What is outside this model

- What the agent does with what it sees: the browser shows the agent the
  page unmasked, and the agent's own code and model provider are its own.
- A compromised control plane or host.
- The website itself: OpenBase does not change what a site learns about the
  browser beyond what the session's settings say.

## How it is tested

These run in CI on every pull request, against a real Docker host and Chromium:

| Test | What it checks |
| --- | --- |
| `TestHostileNeighbour` | From inside one session, as a page that broke out of Chromium's sandbox would: no port of another project's session, of the control plane beyond its own callback, of the database or of the host is reachable; no direct DNS on port 53 to public resolvers; no published ports; separate networks; no link or key of one session opens another. |
| `TestLiveAndMediaLinks` | Links never carry the signing key, open only their own session, expire, and stop working when revoked, one session's or the whole project's; a watch link cannot send input. |
| `TestPrivacy` | Stored frames and screenshots have form fields painted over, inside closed shadow roots too; the DOM recording and the CDP log never hold what was typed; `strict` stores no recording or screenshot. |
| `TestMCP` | Each project sees only its own sessions; a client lists and drives only the sessions it started unless it passes `all=true` or `force=true`. |
| `TestCookieValuesAreNotLogged`, `TestJournalKeepsPageContentOut`, `TestJournalLogsOnlyKnownCommands` | The CDP log never holds cookie, `Authorization` or `Set-Cookie` values, typed text, bodies or page content, and keeps only the method, size and ids of commands it does not know. |
| `TestEncryptionAtRest` | Stored objects are sealed under the project's key and bound to their id; a Vault key that is revoked makes the data unreadable, and restoring it brings the data back. |
| `TestProjectDeletion` | Deleting a project destroys its keys, so its stored objects can no longer be opened, and removes every row it owned. |
| `TestTeardownLeavesNothing` | Cookies, storage, downloads and scratch files of one session are gone from the next, which gets a different sandbox; the root filesystem is read-only; container and network are removed. |

Report a vulnerability as described in [SECURITY.md](../SECURITY.md).