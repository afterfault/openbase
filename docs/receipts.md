<!--
SPDX-FileCopyrightText: 2026 Afterfault
SPDX-License-Identifier: AGPL-3.0-only
-->

# Receipts: signed proof of what a person approved

When [safe-action mode](safe-actions.md) holds a request and a person approves
it, OpenBase issues a **receipt**: a small JSON document, signed with the
project's [Web Bot Auth](web-bot-auth.md) key, that records

- who approved the request, when, and a digest of exactly what they were shown;
- the request itself (method, origin and a salted digest of the full request);
- what the site answered (status and, when one can be found, the order or
  confirmation ID);
- the agent's **sealed choice**: what it set out to buy and where, signed before
  the request left the browser;
- digests of the evidence before and after (the hold screenshot and the response).

Anyone holding the receipt and the project's public key can check it offline.
The order ID is the key later systems match on.

Receipts are version 0: the format may change before v1, and every change
gets a new `version`.

## Getting receipts

Receipts need three things:

1. Safe-action mode on the session (`browserSettings.safeActions`).
2. Web Bot Auth settings and an active key for the project
   (`PUT /v1/x/botauth/settings`, `POST /v1/x/botauth/keys`). The receipt is signed
   with that key and names the project's key directory, so verifiers find the
   key the same way sites do. Without a key, approvals work as before and no
   receipt is issued.
3. A person's approval: through the API, the live view or a handoff link.
   Timeout approvals (`onTimeout: approve`) and MCP approvals get no receipt,
   because no person confirmed them.

The receipt is issued once the approved request has an answer from the site,
and is stored with the session. It is kept after the session ends and is not
removed by retention; deleting the project deletes it.

```sh
openbase receipts list SESSION_ID
openbase receipts show SESSION_ID RECEIPT_ID --out receipt.json
openbase receipts verify receipt.json --key directory.json     # offline
openbase receipts verify receipt.json                          # fetch the receipt's key directory
```

API:

- `GET /v1/x/sessions/{id}/receipts` answers `{"receipts": [...]}`, oldest first.
- `GET /v1/x/sessions/{id}/receipts/{receiptId}` answers one receipt.
- `PUT /v1/x/sessions/{id}/actions/{actionId}/choice` seals the agent's choice for a
  pending action (below).

## Sealing a choice

An agent that knows what it is buying says so before the person decides:

```sh
curl -X PUT "$OPENBASE_URL/v1/x/sessions/$SESSION/actions/$ACTION/choice" \
  -H "X-BB-API-Key: $KEY" -H "Content-Type: application/json" \
  -d '{"product": "Electric kettle, 1.7 l", "store": "https://shop.example", "url": "https://shop.example/p/kettle-17"}'
```

`store` is required; `product` and `url` are optional. Each is plain text (at most
512 characters, URLs 2048, no control characters). The answer, `201`, is the
signed choice record. A second `PUT`, a `PUT` for an action that is no longer
pending, or one for a project without an active key answers `409`.

When the agent seals nothing, OpenBase seals one from the page at the moment
the person confirms: `store` is the page's origin, `url` the page URL, and
`product` the first form field named like a product (`product`, `item`, `sku` and
similar), with `source: "page"`.

Either way the choice is signed **before the approval is passed to the
browser**, so before the request reaches the site and before anything the site
or anyone else answers can influence it. The receipt carries the choice record
and its own signature, and the verifier checks that `sealedAt` is no later than
the confirmation.

Receipts never record offers, commissions, merchant payments or anything a
third party paid for: they say what the agent chose and what the person
approved, nothing else. The agent-side code has no field for such data.

## Format

A receipt file is an envelope:

```json
{"receipt": { ... }, "signature": {"alg": "ed25519", "keyid": "...", "sig": "..."}}
```

### Canonical encoding

Signatures cover the **JSON Canonicalization Scheme** (JCS, RFC 8785) form of
the object, with one restriction: every number is an integer of magnitude at
most 2^53 - 1, so no floating-point formatting is involved. Verifiers also
refuse duplicate keys, invalid UTF-8, U+FFFD (the mark of a lossy decode),
nesting deeper than 32 and documents over 1 MiB.

A receipt with any field the spec does not name, or with a field missing,
fails verification.

### Signatures

- Receipt: Ed25519 over `"openbase-receipt-v0\n"` followed by `JCS(receipt)`.
- Choice: Ed25519 over `"openbase-choice-v0\n"` followed by `JCS(choice.record)`.
- `sig` is the 64-byte signature, base64url without padding. `keyid` is the RFC 7638
  JWK thumbprint of the public key, as Web Bot Auth uses it. `alg` is `ed25519`.

The context strings keep a receipt signature from ever being valid as a
choice signature, an HTTP message signature or a key directory signature made
with the same key.

### Fields

| Field | Meaning |
|---|---|
| `version` | `openbase.receipt/v0` |
| `id` | `rcp_` and 32 lowercase hex digits |
| `issuedAt` | When it was signed |
| `agent.keyid` | The signing key's thumbprint |
| `agent.signatureAgent` | The key directory URL (the project's Web Bot Auth Signature-Agent, with `/.well-known/http-message-signatures-directory` when it names only an origin) |
| `session` | The session ID |
| `actionId` | The held action, `act_` and 12 hex digits |
| `confirmation.by` | `api`, `live-view` or `handoff:...` |
| `confirmation.at` | When the person approved |
| `confirmation.shown.summary` | The one-line summary they saw |
| `confirmation.shown.digest` | SHA-256 of the JCS form of what the approval screen showed: method, URL, host, resource type, masked headers and body fields, frame and page URL, element, summary, warnings and request digest |
| `action.method` | The HTTP method |
| `action.origin` | `scheme://host[:port]` of the request |
| `action.requestDigest` | Salted SHA-256 of the full request (below) |
| `action.heldAt` | When the request was held |
| `result.status` | The site's HTTP status (100 to 599) |
| `result.completedAt` | When the answer arrived |
| `result.orderId`, `result.orderIdSource` | The order or confirmation ID and where it was found (`json`, `location` or `text`); both absent when none was found |
| `choice.record` | The sealed choice: `version` (`openbase.choice/v0`), `session`, `actionId`, `sealedAt`, `source` (`agent` or `page`), `product`, `store`, `url`, `agent` |
| `choice.signature` | Its signature, by the same key |
| `proof.before` | SHA-256 of the screenshot taken when the request was held (absent without one); the screenshot is at `GET .../actions/{actionId}/screenshot` |
| `proof.after` | The response digest (below) |

Times are UTC with milliseconds, `2026-12-01T10:00:05.000Z`, and must satisfy
`heldAt <= sealedAt <= confirmation.at <= completedAt <= issuedAt`.

**Request digest.** `sha256:` and the hex SHA-256 of
`"openbase-request-v0\n" || salt || method || 0x00 || url || 0x00 || body`, with a
random 32-byte salt per request. The salt keeps anyone holding the receipt from
guessing low-entropy fields such as a card number. The operator keeps it and can
open the commitment to someone who holds the request.

**Response digest.** `sha256:` and the hex SHA-256 of
`"openbase-response-v0\n" || status || 0x00 || location || 0x00 || body`, the status
in decimal. The body is the response body when the browser could read it (not a
redirect, at most 4 MiB); otherwise it is empty.

**Order ID.** Looked for in this order: a JSON body's `orderId`, `orderNumber`,
`confirmationNumber` and similar keys (top level or under `order`, `confirmation`,
`booking`, `data`, `result`); the redirect's query (`?order=...`) or path
(`/orders/ID`, `/confirmation/ID`, `/thank-you/ID`); then the page text ("Order #1001",
"Confirmation number: AB-77"). An ID is 1 to 64 letters, digits, `-` or `_`, with at
least one digit. A site whose answer matches none of these gets a receipt
without an order ID.

## Verifying

`openbase receipts verify FILE` checks, in order:

1. The file is canonical-compatible JSON with exactly the fields above.
2. Every field is well formed and the times are in order.
3. The choice belongs to the same session and action and names the same key directory.
4. Both signatures verify with a key from the key set whose thumbprint is the
   `keyid`, and the key was valid (`nbf`, `exp`) when the receipt was issued and the
   choice sealed.

Keys come from:

- `--key FILE`: a JWK or a key directory saved earlier (offline, no network);
- `--directory URL`: a key directory to fetch;
- otherwise the receipt's `agent.signatureAgent`, fetched over https with no redirects.

A key that was revoked or rotated out is no longer in the live directory, so
verify old receipts offline with a copy of the directory saved while the key was
published. `--json` prints the verified receipt.

The verifier is the Go package `internal/receipt`: standard library only, no
OpenBase imports, so it can move into its own module.

## Test vector

Key seed: the 32 bytes `00 01 02 ... 1f`. Public key
(`internal/receipt/testdata/vector-key.json`):

```json
{
  "kty": "OKP",
  "crv": "Ed25519",
  "kid": "1IG2tMH7J2wbJZnOf8LJzQitKf7LMvoAElsuDMVM54Y",
  "x": "A6EHv_POEL4dcN0Y50vAmWfk1jCbpQ1fHdyGZBJVMbg"
}
```

Receipt (`internal/receipt/testdata/vector-receipt.json`):

```json
{
  "receipt": {
    "version": "openbase.receipt/v0",
    "id": "rcp_00112233445566778899aabbccddeeff",
    "issuedAt": "2026-12-01T10:00:06.250Z",
    "agent": {
      "keyid": "1IG2tMH7J2wbJZnOf8LJzQitKf7LMvoAElsuDMVM54Y",
      "signatureAgent": "https://bots.example.com/.well-known/http-message-signatures-directory"
    },
    "session": "4f1c2a9e-1b7d-4c6e-9a51-2d3f8e0b7c11",
    "actionId": "act_0123456789ab",
    "confirmation": {
      "by": "live-view",
      "at": "2026-12-01T10:00:05.000Z",
      "shown": {
        "summary": "POST shop.example/checkout (card_number, item, qty)",
        "digest": "sha256:baaf53622a51d975235f276287bdc1b64aa4640c77142cbca076877d9eac6815"
      }
    },
    "action": {
      "method": "POST",
      "origin": "https://shop.example",
      "requestDigest": "sha256:a9d6ff036275399f3667da64f6b29cc3fe9d33c2a06debb698a493677733b9c8",
      "heldAt": "2026-12-01T10:00:01.500Z"
    },
    "result": {
      "status": 200,
      "completedAt": "2026-12-01T10:00:06.000Z",
      "orderId": "1001",
      "orderIdSource": "text"
    },
    "choice": {
      "record": {
        "version": "openbase.choice/v0",
        "session": "4f1c2a9e-1b7d-4c6e-9a51-2d3f8e0b7c11",
        "actionId": "act_0123456789ab",
        "sealedAt": "2026-12-01T10:00:02.000Z",
        "source": "agent",
        "product": "Electric kettle, 1.7 l",
        "store": "https://shop.example",
        "url": "https://shop.example/p/kettle-17",
        "agent": {
          "keyid": "1IG2tMH7J2wbJZnOf8LJzQitKf7LMvoAElsuDMVM54Y",
          "signatureAgent": "https://bots.example.com/.well-known/http-message-signatures-directory"
        }
      },
      "signature": {
        "alg": "ed25519",
        "keyid": "1IG2tMH7J2wbJZnOf8LJzQitKf7LMvoAElsuDMVM54Y",
        "sig": "mYcrC6zCPODoCIPDB3SKBRrRovsA6imzqy9RoX64P0lCRpdPG9Pt8rH51lMiZSB5Fy5A6gt8hOE9taOcIzUDBw"
      }
    },
    "proof": {
      "before": "sha256:8f8cbb7dcf46e0bc7d53265749a6c17d116093a6ba95e442764060c76fd4a86c",
      "after": "sha256:a7ae850f885f0a2e769b151a349b367c737c3059b7164f7c010b835bbab2b839"
    }
  },
  "signature": {
    "alg": "ed25519",
    "keyid": "1IG2tMH7J2wbJZnOf8LJzQitKf7LMvoAElsuDMVM54Y",
    "sig": "tsJveCpko_J3ONdILgtnKm4aymyCgXugjz5EeUXgWlkuBYTNxmxTyl-a7VBKQLFJlzRxHB8u7-nZdFsK5P3QDg"
  }
}
```

`internal/receipt/testdata/vector-signing-input.txt` holds the exact bytes the
receipt signature covers. Ed25519 signatures are deterministic, so an
implementation that signs the same receipt with the same seed must produce the
same `sig`. `go test ./internal/receipt -run TestVector` checks all three files.

## Trust model

- **The control plane signs**, with the project key, after it has recorded the
  person's confirmation and before it passes the approval to the browser. The
  sandbox reports the answer; the control plane checks that the request it
  reports is the one that was approved (same request digest, same decider)
  before signing. A receipt is issued at most once per action.
- **What a receipt proves**: that the operator holding the project key stated
  these facts and committed to them at signing time. It does not prove the site
  fulfilled the order, and a site's answer is only as truthful as the site.
- **What it does not prove**: that a human, rather than a program holding the
  project's API key, pressed approve. `confirmation.by` says which channel was
  used; handoff links name the person's link.
- **Online verification lasts as long as the key is published.** Save the
  directory alongside receipts that must outlive a key rotation.

## Limits

- Only requests held by safe-action mode get receipts. Requests a rule allows
  or that safe-action mode does not hold are not covered.
- A response the browser cannot read (a download, a body over 4 MiB, a
  redirect body) is digested without its body, and its order ID can come only
  from the Location header.
- The order ID is found by pattern, not by understanding the page. A page that
  shows an unrelated number next to "order #" may give a wrong ID; a page that
  phrases it differently gives none.
- One receipt per approved action. A request the browser sends again on its
  own (a reload) is a new request and is held again.
