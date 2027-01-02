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

Receipts are version 0. A payment a [mandate](mandates.md) approved gets
version 1, which adds the mandate, the charge and the transaction (see
[Mandate receipts](#mandate-receipts)). Every change to the format gets a new
`version`.

## Getting receipts

Receipts need three things:

1. Safe-action mode on the session (`browserSettings.safeActions`).
2. Web Bot Auth settings and an active key for the project
   (`PUT /v1/x/botauth/settings`, `POST /v1/x/botauth/keys`). The receipt is signed
   with that key and names the project's key directory, so verifiers find the
   key the same way sites do. Without a key, approvals work as before and no
   receipt is issued.
3. A person's approval: through the API, the live view or a handoff link,
   naming the record the person was shown (below). Timeout approvals
   (`onTimeout: approve`) and MCP approvals get no receipt, because no person
   confirmed them.

The receipt is issued once the approved request has an answer from the site,
and is stored with the session. By default it is kept after the session ends
and is not removed by retention; deleting the project deletes it. A project
whose retention rules say otherwise deletes receipts one at a time
(`DELETE .../receipts/{receiptId}`, `openbase receipts delete`).

## What an approval names

Every action record the API serves (`GET .../actions`, `GET .../actions/{actionId}`,
the live view) carries `shownDigest`: the control plane's digest of that record
as an approver is shown it, the same value a receipt signs as
`confirmation.shown.digest`. A client that shows a record passes it back:

```sh
curl -X POST "$OPENBASE_URL/v1/x/sessions/$SESSION/actions/$ACTION/approve" \
  -H "X-BB-API-Key: $KEY" -H "Content-Type: application/json" \
  -d '{"shownDigest": "sha256:..."}'
```

The control plane compares it with the agent's live record and with its own
stored record and answers `409` when either differs: the record changed after
it was shown (its page details arrived, say, or the sandbox swapped the
request), so read it again and decide on what it shows now. A record with
`"describing": true` is about to change that way. A held request's
fields (method, URL, headers, body, request digest) are fixed once stored, and
its page details (page and frame URL, element) can be added once, never
changed; a report that changes them is refused. The receipt describes the
stored record, which is the one the person was shown.

The live view and `openbase actions approve` send it: `actions show` prints it,
`actions approve --shown DIGEST` approves only that record, and without
`--shown` the command reads the record and approves what it read. An approval
without `shownDigest` still works, as before, but gets no receipt.

```sh
openbase receipts list SESSION_ID
openbase receipts show SESSION_ID RECEIPT_ID --out receipt.json
openbase receipts verify receipt.json --key directory.json     # offline
openbase receipts verify receipt.json --expect-agent https://bots.example.com/.well-known/http-message-signatures-directory
openbase receipts delete SESSION_ID RECEIPT_ID
```

API:

- `GET /v1/x/sessions/{id}/receipts` answers `{"receipts": [...]}`, oldest first.
- `GET /v1/x/sessions/{id}/receipts/{receiptId}` answers one receipt.
- `DELETE /v1/x/sessions/{id}/receipts/{receiptId}` deletes one receipt (`204`).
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
the person confirms, with `source: "page"`: `store` is the page's origin, `url`
the page's origin and path (never its query or fragment, which often carry
personal or session data), and `product` the first form field named `product`,
`product_id`, `item`, `item_id` or `sku`. Fields such as `name` or `title` often
hold the buyer's details and never count, and a value that looks personal (an
email address, a phone or card number, a street address) is left out, so
`product` is empty. A receipt is kept until its project is deleted, so it
holds no personal data the agent did not put in its own sealed choice.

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
| `proof.before` | SHA-256 of the screenshot taken when the request was held (absent without one). It is a commitment, valid on its own: the screenshot is at `GET .../actions/{actionId}/screenshot` while the session's retention keeps it, and once it is deleted the digest still verifies and still proves what a later-produced copy must hash to |
| `proof.after` | The response digest (below) |

Times are UTC with milliseconds, `2026-12-01T10:00:05.000Z`, and must satisfy
`heldAt <= sealedAt <= confirmation.at <= completedAt <= issuedAt`. `issuedAt`,
`confirmation.at` and an agent choice's `sealedAt` come from the control plane's
clock; `heldAt` and `completedAt` from the sandbox's, clamped into that order
(`completedAt` is never later than `issuedAt`), so a skewed sandbox clock can
neither post-date a receipt nor break its order.

**Request digest.** `sha256:` and the hex SHA-256 of
`"openbase-request-v0\n" || salt || method || 0x00 || url || 0x00 || body`, with a
random 32-byte salt per request. The salt keeps anyone holding the receipt from
guessing low-entropy fields such as a card number. The operator keeps it and can
open the commitment to someone who holds the request.

**Response digest.** `sha256:` and the hex SHA-256 of
`"openbase-response-v0\n" || status || 0x00 || location || 0x00 || body`, the status
in decimal. The body is the response body when the browser could read it; otherwise it is
empty. It is read only when the response declares its size (`Content-Length`)
before it is read: at most 4 MiB, or for a gzip or deflate body at most 32 KiB
encoded (whose decoded size is bounded). A redirect, a body of unknown size, a
larger one or another encoding is not read, so reading it can never end the
session.

**Order ID.** Looked for in this order: a JSON body's `orderId`, `orderNumber`,
`confirmationNumber`, `order` and similar keys (top level or under `order`,
`confirmation`, `booking`, `data`, `result`); the redirect's query (`?order=...`,
`?orderId=...` and the same names) or path (`/orders/ID`, `/confirmation/ID`,
`/thank-you/ID`); then the page text, first with a qualifier ("Order #1001",
"Confirmation number: AB-77"), then with a colon alone ("Order: 1001"). An ID is 1 to
64 letters, digits, `-` or `_`, with at least one digit. A count is not an ID
("Order: 2 items", "Reservation: 7 nights", "Booking #2 of 3"), nor is a status
word or a value that looks like an access token or session ID (16 or more
characters, all hex with letters, or mixed upper and lower case with digits). With
no confident match the receipt has no order ID.

## Verifying

`openbase receipts verify FILE` checks, in order:

1. The file is canonical-compatible JSON with exactly the fields above.
2. Every field is well formed and the times are in order.
3. The choice belongs to the same session and action and names the same key directory.
4. Both signatures verify with a key from the key set whose thumbprint is the
   `keyid`, and the key was valid (`nbf`, `exp`) when the receipt was issued and the
   choice sealed.

The key must come from something the caller trusts, one of:

- `--key FILE`: a JWK or a key directory saved earlier (offline, no network);
- `--directory URL`: a key directory to fetch;
- `--expect-agent URL`: the Signature-Agent the caller expects; the receipt must
  name exactly it (`agent.signatureAgent`, ignoring a trailing `/`), and its key
  directory is fetched over https with no redirects.

With none of them the receipt is not valid. A receipt's own
`agent.signatureAgent` proves nothing by itself: anyone can sign a receipt
with their own key and name their own directory. `--expect-agent` may be given
with `--key` or `--directory` too. A key that was revoked or rotated out is no
longer in the live directory, so verify old receipts offline with a copy of the
directory saved while the key was published. `--json` prints
`{"valid": true, ...}` with the verified receipt, or `{"valid": false, "reason":
...}`; an invalid receipt exits with status 1 either way.

## Mandate receipts

A payment approved by a [mandate](mandates.md) has `version`
`openbase.receipt/v1` and `confirmation.by` `mandate:<id>`, with three more
members, all signed with the rest:

| Field | Meaning |
|---|---|
| `mandate` | The mandate file as the person signed it (`{"mandate": ..., "signature": ...}`) |
| `charge.spentBefore`, `charge.spentAfter`, `charge.use` | The mandate's spend before and after this payment, and which payment of its count this was |
| `transaction.kind`, `.source` | `checkout`, `payment_api` or `x402`, and the structured data the amount came from |
| `transaction.merchantOrigin` | The request's origin (equal to `action.origin`) |
| `transaction.amount`, `.currency` | The amount, canonical in the currency's minor units |
| `transaction.orderId` | The result's order ID, only from the response's JSON or redirect (a receipt whose order ID came from page text has none) |
| `transaction.requestDigest` | Equal to `action.requestDigest` |
| `transaction.settlement` | For x402: `network`, `transaction`, `payer` from the resource's settlement response |

On top of the checks above, verify checks the mandate's own signature by its
`user` key and that the payment was inside it: the confirmation names it,
`confirmation.at` is in its window, the origin and kind are in its scope, the
currency is its currency, the amount is above zero and at most
`perTransaction`, `spentAfter = spentBefore + amount <= maxAmount`, and
`1 <= use <= maxCount`. A version 0 receipt with these members, or a version
1 receipt without them, is invalid. The mandate's signature proves only that
its `user` key signed it: `--mandate-key FILE` (the private key file the CLI
wrote, or a public JWK) requires that key to be the one you trust.

The verifier is the Go package `internal/receipt`: standard library only, no
OpenBase imports, so it can be used, or moved into its own module, without the
rest of OpenBase.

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

The control plane signs, with the project key. The sandbox (the agent
running in the session's browser) holds the request and reports what the
site answered. A compromised sandbox can lie in its reports, so a receipt
separates what the control plane checked from what it took on the sandbox's
word.

| Field | Checked by the control plane | The sandbox's word |
|---|---|---|
| `confirmation.by`, `confirmation.at` | Recorded by the control plane when the person's approval arrived, before it was passed on | |
| `confirmation.shown` | The stored record the approval named (`shownDigest`), unchanged since it was stored | The record's content: what the sandbox reported it held |
| `action.method`, `action.origin`, `action.requestDigest` | Taken from the stored record; the sandbox's report of the response must name the same request digest and decider | That the request the browser sent is the one the digest commits to |
| `action.heldAt` | Clamped to no later than `sealedAt` | The time |
| `choice` (agent) | Sealed and timed by the control plane, only while the action was pending and before any approval was recorded | |
| `choice` (page) | Sealed by the control plane at approval, from the stored record | The page URL and form fields it reported |
| `result.status`, `result.orderId`, `proof.after` | Well formed | All of it: the site's answer as the sandbox read it |
| `result.completedAt` | Clamped between `confirmation.at` and `issuedAt` | The time |
| `proof.before` | | The screenshot it took |
| `issuedAt`, `id`, `agent` | Set by the control plane | |

- **What a receipt proves**: that the operator holding the project key stated
  these facts and committed to them at signing time, with the split above. It
  does not prove the site fulfilled the order, and a site's answer is only as
  truthful as the site and the sandbox that read it.
- **What it does not prove**: that a human, rather than a program holding the
  project's API key, pressed approve. `confirmation.by` says which channel was
  used; handoff links name the person's link.
- **A failed approval stays recorded.** When the call that passes an approval
  to the sandbox fails, the sandbox may have sent the request, so the approval
  is kept and no choice can be sealed after it. Only a definite refusal (the
  action was already decided, or is gone) takes it back.
- **One receipt per action**, issued at most once.
- **Online verification lasts as long as the key is published.** Save the
  directory alongside receipts that must outlive a key rotation.

**Proof hashes and verify proofs.** `proof.before` and `proof.after` are the
hold screenshot's and the response's digests, not links to a
[verify](verify.md) proof: a verify proof is a folder written on the caller's
side (attached to a pull request, say), never stored with the session, so the
control plane has no proof to link. The proof's `manifest.json` names the
session it ran in, so the link runs the other way: from a proof to its session
and that session's receipts.

## Design choices

- **The control plane signs, not the sandbox.** The control plane records the
  approval itself before passing it on, and the sandbox only reports the
  site's answer, so a sandbox that escaped the browser cannot make a receipt
  for an approval nobody gave.
- **One key for requests and receipts.** Receipts use the project's Web Bot
  Auth key and directory: one place to publish, rotate and revoke, and
  verifiers find the key the way sites do. The context strings keep each
  signature valid in one place only.
- **Kept past session retention.** Receipts are small and are the record
  later systems match orders on, so they stay until the project is deleted
  or one is deleted through the API. For the same reason they hold no
  personal data the agent did not seal itself.
- **Approvals without `shownDigest` still work**, with no receipt, so
  existing clients keep working.

## Limits

- Only requests held by safe-action mode get receipts. Requests a rule allows
  or that safe-action mode does not hold are not covered.
- A response whose body is not read (a redirect, a body of unknown size, over
  4 MiB, or compressed past 32 KiB or with another encoding) is digested
  without its body, and its order ID can come only from the Location header.
- The order ID is found by pattern, not by understanding the page. A page that
  shows an unrelated number next to "order #" may give a wrong ID; a page that
  phrases it differently gives none.
- One receipt per approved action. A request the browser sends again on its
  own (a reload) is a new request and is held again.
