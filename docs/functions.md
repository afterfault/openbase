# Functions

Functions run your browser automation code on the OpenBase server, next to the
browser. They follow Browserbase Functions: you define handlers with
`defineFn` from `@browserbasehq/sdk-functions`, deploy the project, then invoke
a function by id. Each invocation gets a fresh browser session.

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
OPENBASE_API_URL=http://127.0.0.1:8080 OPENBASE_API_KEY=... \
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
`[REDACTED]` before they are stored. History: `GET /v1/functions/versions/{id}/invocations`
(optionally `?status=`) and, across all functions, `GET /v1/x/functions/invocations`.
The dashboard lists functions and recent invocations under **Functions**.

## Isolation and limits

Each build and invocation is its own container: no network interface, read-only root,
all capabilities dropped, `no-new-privileges`, a 256 MiB `/tmp`, a PID limit, and
`OPENBASE_FUNCTION_MEMORY` (default 512m, no swap) and `OPENBASE_FUNCTION_CPUS`
(default 1). Its only way out is a Unix socket shared with the invocation's
session agent: the CDP connection and all HTTP(S) traffic go through it, and HTTP
leaves through the session's egress proxy, so a function reaches exactly what its
session may (no loopback, private ranges, cloud metadata or the control plane).
An invocation ends at `OPENBASE_FUNCTION_MAX_DURATION` (default 15m) or its
session's timeout, whichever is sooner; the session is released when it ends.

## Secrets

Secrets are attached to functions and read through `ctx.secrets`. Values are
sealed by the client with HPKE (X25519, HKDF-SHA256, AES-256-GCM) to the key from
`GET /v1/secrets/keypair`, as the Browserbase SDK does, then re-encrypted at rest
with a key derived from `OPENBASE_SECRET_KEY`. No endpoint returns a value.

```bash
curl -s -X POST http://127.0.0.1:8080/v1/functions/$FN/secrets -H "X-BB-API-Key: $KEY" \
  -H 'content-type: application/json' -d "{\"secretId\":\"$SECRET\"}"
```
