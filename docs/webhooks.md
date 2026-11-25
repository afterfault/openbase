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
| `recording.ready` | its replay is encoded | `sessionId`, `pages` |
| `functions.builds.running` / `.completed` / `.failed` | build state changes | the build |
| `functions.invocations.pending` / `.running` / `.completed` / `.failed` | invocation state changes | the invocation |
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
cannot be replayed. Any Standard Webhooks library verifies these requests:

```ts
import { Webhook } from "standardwebhooks";
const event = new Webhook(secret.slice("whsec_".length)).verify(rawBody, headers);
```

## Retries and the delivery log

A delivery succeeds on any 2xx within 20 seconds. Otherwise it is retried after
`OPENBASE_WEBHOOK_RETRY_BASE` (default 30s), doubling up to 24 h between tries,
for `OPENBASE_WEBHOOK_MAX_ATTEMPTS` attempts (default 8). After
`OPENBASE_WEBHOOK_DISABLE_AFTER` consecutive failed deliveries (default 20) the
endpoint is disabled; `PATCH /v1/webhooks/{id}` with `{"enabled": true}` turns it
back on. *OpenBase extensions:*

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
