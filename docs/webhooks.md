# Webhooks

Projects register HTTPS endpoints for events. Deliveries are signed, retried
and logged.

```bash
curl -s http://127.0.0.1:8080/v1/webhooks -H "X-BB-API-Key: $KEY" -H 'content-type: application/json' \
  -d '{"endpoint":"https://example.com/hooks","eventTypes":["session.ended","functions.invocations.completed"]}'
```

The response carries `secret` (`whsec_...`) once; store it. `GET` never returns it.

## Events

| Type | When | `data` |
| --- | --- | --- |
| `session.created` | a session is created | `sessionId`, `status`, `createdAt` |
| `session.started` | its browser is running | `sessionId`, `startedAt` |
| `session.ended` | it ends | `sessionId`, `status`, `reason` (the failure reason, else the final status in lower case), `detail`, `endedAt` |
| `recording.ready` | its recording is rendered to video | `sessionId`, `pages` |
| `functions.builds.running` / `.completed` / `.failed` | build state changes | the build |
| `functions.invocations.pending` / `.running` / `.completed` / `.failed` | invocation state changes | the invocation |
| `session.action.held` | a safe-action session holds a request ([safe-actions.md](safe-actions.md)) | `sessionId`, `action` (the record, without the screenshot) |
| `session.action.decided` | a held request is approved, rejected or times out | `sessionId`, `action` |
| `session.challenge.detected` | a stealth session's page shows a CAPTCHA or bot challenge ([stealth.md](stealth.md#captchas-and-bot-challenges)) | `sessionId`, `challenge` (without the screenshot) |
| `session.challenge.resolved` | that challenge is gone from the page | `sessionId`, `challenge` |
| `run.completed` | an agent run (`/v1/x/runs`, MCP) reaches a final status, including the idle sweep's `aborted` | `runId`, `sessionId`, `source`, `status`, `outcome`, `score`, `stepCount`, `startedAt`, `endedAt` |

`function.invocation.completed` is accepted as an alias of
`functions.invocations.completed`. Every body is

```json
{ "id": "evt_…", "type": "session.ended", "timestamp": "2026-11-25T10:00:00Z", "projectId": "…", "data": { … } }
```

## Verifying signatures

Requests follow [Standard Webhooks](https://www.standardwebhooks.com), as Browserbase's do:

- `webhook-id`: the event id, the same on every retry (use it to drop duplicates);
- `webhook-timestamp`: Unix seconds of this attempt;
- `webhook-signature`: `v1,<base64(HMAC-SHA256(key, id + "." + timestamp + "." + body))>`,
  where `key` is the base64 after `whsec_`. During a rotation there are two
  signatures, space-separated; accept either.

Reject timestamps more than five minutes from your clock, so a captured request
cannot be reused. Any Standard Webhooks library verifies these requests:

```ts
import { Webhook } from "standardwebhooks";
const event = new Webhook(secret.slice("whsec_".length)).verify(rawBody, headers);
```

## Delivery guarantees

Delivery is **at least once and unordered**. A server that stops mid-delivery
sends that delivery again later, retries interleave with new events, and several
deliveries to one endpoint may be in flight at once. Every delivery of one event,
retries and redeliveries included, carries the same `webhook-id` header (the
event id), so a receiver dedupes by storing the `webhook-id` values it has
processed and skipping repeats, and orders by the event's `timestamp` when order
matters.

## Retries and the delivery log

A delivery succeeds on any 2xx within 20 seconds. Otherwise it is retried after
`OPENBASE_WEBHOOK_RETRY_BASE` (default 30s), doubling up to 24 h between tries,
for `OPENBASE_WEBHOOK_MAX_ATTEMPTS` attempts (default 8). A delivery whose
attempts are all used up is a failed delivery; after
`OPENBASE_WEBHOOK_DISABLE_AFTER` consecutive failed deliveries (default 20; retried
attempts do not count) the endpoint is disabled and its pending deliveries are
paused. `PATCH /v1/webhooks/{id}` with `{"enabled": true}` turns it back on and
resumes the paused deliveries two per second, so a recovering endpoint is not
flooded. Attempts cut short by a server shutdown are not failures; they are sent
again.

Delivery runs in a pool of `OPENBASE_WEBHOOK_WORKERS` senders (default 16), with
at most `OPENBASE_WEBHOOK_ENDPOINT_CONCURRENCY` deliveries in flight per endpoint
(default 2) and `OPENBASE_WEBHOOK_PROJECT_CONCURRENCY` per project (default 8),
so one slow endpoint cannot hold up the others. A project may have up to
`OPENBASE_WEBHOOK_MAX_ENDPOINTS` endpoints (default 20; creating more answers
`400`). Delivered and failed deliveries are deleted after
`OPENBASE_WEBHOOK_LOG_RETENTION` (default 720h, 30 days). *OpenBase extensions:*

- `GET /v1/x/webhooks/{id}/deliveries` lists recent deliveries with status,
  attempts and the last response code, plus the endpoint's `enabled` flag and
  `consecutiveFailures` count (the Browserbase webhook object has neither, so
  they are not on `/v1/webhooks`);
- `POST /v1/x/webhooks/{id}/deliveries/{deliveryId}/redeliver` sends one again
  (`202`).

## Rotating the secret

`POST /v1/webhooks/{id}/secret` returns a new secret. The old one keeps signing
alongside it for 24 hours; rotating again inside that window answers `429` unless
the body is `{"revokeImmediately": true}`, which drops the old secret at once.

## Endpoint safety

Endpoints must be `https` (`OPENBASE_WEBHOOK_ALLOW_HTTP=true` permits `http`, for
development), without credentials or fragments. Each delivery resolves the host
and dials only addresses the egress policy allows, so an endpoint cannot point the
server at loopback, private ranges, cloud metadata or the control plane, and DNS
rebinding does not help. Redirects are not followed.
