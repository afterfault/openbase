# Functions

Functions run your browser automation code on the OpenBase server, next to the
browser. They follow Browserbase Functions: you define handlers with
`defineFn` from `@browserbasehq/sdk-functions`, deploy the project, then invoke
a function by id. Each invocation gets a fresh browser session.

![The dashboard's Functions tab with recent invocations](media/demos/functions.png)

Functions need the function runtime image (`openbase/functions`, built by
`make image`), named by `OPENBASE_FUNCTION_IMAGE`, and the Docker runtime: with
`OPENBASE_RUNTIME=kubernetes` the Functions endpoints answer `501`.

## Write

```ts
// index.ts
import { defineFn } from "@browserbasehq/sdk-functions";
import { chromium } from "playwright-core";
import { z } from "zod";

defineFn("title", async (ctx, params) => {
  const browser = await chromium.connectOverCDP(ctx.session.connectUrl);
  const page = browser.contexts()[0].pages()[0];
  await page.goto(params.url);
  return { title: await page.title(), token: ctx.secrets.API_TOKEN !== undefined };
}, {
  parametersSchema: z.object({ url: z.string().url() }),
  sessionConfig: { browserSettings: { viewport: { width: 1280, height: 720 } } },
});
```

- `ctx.session` is the pre-created session: `id` and `connectUrl` (a CDP URL for
  Playwright, Puppeteer or raw CDP).
- `ctx.secrets` holds the secrets attached to the function, by key.
- `params` is validated against `parametersSchema` (zod) when one is given.
- The return value must be JSON-serialisable, at most 4 MiB. A thrown error fails
  the invocation with its message.
- `playwright-core`, `puppeteer-core`, `zod` and `@browserbasehq/sdk-functions`
  are preinstalled. Your own files are bundled with Bun at build time (TypeScript
  works). Other npm packages are **not** installed: builds have no network, and the
  CLI does not upload `node_modules`. Copy a package's source into the project if
  you need it.

## Deploy

```bash
OPENBASE_URL=http://127.0.0.1:8080 OPENBASE_API_KEY=... \
  openbase functions deploy --dir . --entrypoint index.ts
```

The CLI packs the directory (skipping `node_modules`, `.git`, `.env*`, `.browserbase` and
symlinks), uploads it to `POST /v1/functions/builds`, waits for the build and prints
one `id<TAB>name` line per function. The Browserbase CLI works too: point it at
OpenBase with its base-URL setting; the upload is the same multipart request
(`metadata` with `{"entrypoint": "..."}` and a gzip tar `archive`).

A build runs in its own container with no network, and fails with one of:
`BUILD_FAILED`, `TIMED_OUT` (past `OPENBASE_FUNCTION_BUILD_TIMEOUT`),
`NO_MANIFESTS_FOUND`, `TOO_MANY_MANIFESTS` (over 50), `MANIFEST_TOO_LARGE`,
`INVALID_SESSION_CREATE_PARAMS` or `INTERNAL_ERROR`. Build logs are at
`GET /v1/functions/builds/{id}/logs`. Deploying a function name again adds a new
version; invocations use the latest.

## Invoke

```bash
curl -s http://127.0.0.1:8080/v1/functions/$FN/invoke -H "X-BB-API-Key: $KEY" \
  -H 'content-type: application/json' -d '{"params":{"url":"https://example.com"}}'
```

The answer is `202` with the invocation (`PENDING`, with its `sessionId`). Poll
`GET /v1/functions/invocations/{id}` until `COMPLETED` or `FAILED`, or subscribe to
the `functions.invocations.*` webhooks. `sessionCreateParams` in the request
replaces the function's `sessionConfig` for that call. Failures carry a `cause`:
`WORKLOAD_ERROR` (thrown error, memory limit, oversized result), `TIMED_OUT` or
`INTERNAL_ERROR`.

Logs (`console.*`, up to 10,000 lines of 8 KiB) are at
`GET /v1/functions/invocations/{id}/logs`; secret values are replaced with
`[REDACTED]` before they are stored. Redaction covers each attached secret as
printed whole, JSON-escaped, base64 (standard and URL alphabets, padded or not,
also inside a longer base64 string), URL-encoded (Go and JavaScript styles), each
line of a multi-line value such as a PEM key (lines of 8 or more characters), each
string field of a JSON value such as a service-account key, and a value split
across log lines. Values shorter than 4 characters are not redacted. Redaction
is a safety net, not a guarantee: code that transforms a secret (hashes it,
reverses it, prints it a character at a time) can still leak it, so do not log
secrets.

Results are JSON of up to 4 MiB; any UTF-8, emoji included, comes back as sent. History: `GET /v1/functions/versions/{id}/invocations`
(optionally `?status=`) and, across all functions, `GET /v1/x/functions/invocations`.
The dashboard lists functions and recent invocations under **Functions**.

## Isolation and limits

Functions run customer code. On Docker they are **off unless enabled**:
`OPENBASE_FUNCTIONS_ENABLED=true` turns them on, `false` keeps them off, and when
unset they are on only if `OPENBASE_DOCKER_RUNTIME` is a sandboxing runtime
(`runsc`, `runsc-*` or `kata*`). Under plain `runc` a function container
shares the host kernel, so a kernel exploit escapes it; the server logs a warning
when Functions are enabled under `runc`. Use gVisor or Kata for code you do not
trust. While disabled, deploys and invocations answer `501`; existing records stay
readable.

Each build and invocation is its own container: no network interface, read-only root,
all capabilities dropped, `no-new-privileges`, the sessions' seccomp profile
(`OPENBASE_SECCOMP_PROFILE`), no Docker log driver (output is read live and
stored by OpenBase), a 256 MiB `/tmp`, a PID limit, and
`OPENBASE_FUNCTION_MEMORY` (default 512m, no swap) and `OPENBASE_FUNCTION_CPUS`
(default 1). Its only way out is a Unix socket shared with the invocation's
session agent: the CDP connection and all HTTP(S) traffic go through it, and HTTP
leaves through the session's egress proxy, so a function reaches exactly what its
session may (no loopback, private ranges, cloud metadata or the control plane).
An invocation ends at `OPENBASE_FUNCTION_MAX_DURATION` (default 15m) or its
session's timeout, whichever is sooner; the session is released however it
ends, failures and timeouts included.

## Capacity, queueing and restarts

At most `OPENBASE_FUNCTION_CONCURRENCY` builds and invocations run at once per
server (default 4), and at most `OPENBASE_FUNCTION_PROJECT_CONCURRENCY` per project
(default 2). An invocation takes its slot before its session is created, so
waiting work holds no browser. Up to `OPENBASE_FUNCTION_QUEUE_MAX` (default 50)
deploys and invocations per project may wait; past that the request answers
`429`. Work still waiting after `OPENBASE_FUNCTION_QUEUE_TIMEOUT` (default 5m)
fails with `TIMED_OUT`.

Each build and invocation is leased to the server running it for
`OPENBASE_FUNCTION_LEASE` (default 60s), renewed every third of that, and its
container is labelled with the server's replica id. So several control planes
can share one database: a server fails (`INTERNAL_ERROR`) and removes the
containers of only work whose lease has lapsed, meaning its server died, and
leaves other servers' running work alone. A server that shuts down cleanly fails
its own running work at once. Browser sessions are not yet shared between
servers: the session of a dead server's invocation keeps running until a server
starts and adopts it, then ends at its own timeout.

## Retention

Finished invocations, builds that produced no version, and their logs are
deleted once past their `expiresAt`; a build that produced versions keeps its
record but loses its logs. Archives and bundles nothing refers to any more are
removed from the blob store. The sweep runs hourly.

## Secrets

Secrets are attached to functions and read through `ctx.secrets`. Values are
sealed by the client with HPKE (X25519, HKDF-SHA256, AES-256-GCM) to the key from
`GET /v1/secrets/keypair`, as the Browserbase SDK does, then re-encrypted at rest
with a key derived from `OPENBASE_SECRET_KEY`. No endpoint returns a value.

```bash
curl -s -X POST http://127.0.0.1:8080/v1/functions/$FN/secrets -H "X-BB-API-Key: $KEY" \
  -H 'content-type: application/json' -d "{\"secretId\":\"$SECRET\"}"
```
