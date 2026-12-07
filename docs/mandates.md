<!--
SPDX-FileCopyrightText: 2026 Afterfault
SPDX-License-Identifier: AGPL-3.0-only
-->

# Mandates: payments a person signed for in advance

Off by default. A mandate is a bounded permission to pay that a person signs
with their own Ed25519 key: "up to $200 on airline.example, at most $150 per
payment, three payments, valid for two hours". A
[safe-action](safe-actions.md) session that names it has each held payment
whose amount is read from structured data approved within those bounds, the
budget charged first and atomically, and the payment's
[receipt](receipts.md) records the mandate, the charge and the transaction,
so anyone can check offline that the agent stayed inside what the person
signed.

Anything a mandate does not cover is held for a person, as without one.

## The story

```bash
openbase mandates keygen                     # once: ~/.openbase/mandate-key.json, 0600
openbase mandates signers add --label "Ana"  # registers the public half only
openbase mandates create --origin https://airline.example --origin 'https://*.airline.example' \
  --currency USD --max 200.00 --per 150.00 --count 3 --valid 2h \
  --description "Flights for the Lisbon trip"
# Created mandate mdt_6f0c...: up to 200.00 USD at https://airline.example, ...
```

```json
POST /v1/sessions
{"browserSettings": {"safeActions": {"mode": "hold", "mandates": ["mdt_6f0c..."]}}}
```

The agent books a $120 flight: the checkout request is held, its amount is
read from the request's JSON, the mandate covers it, the control plane
charges 120.00 of the 200.00 and approves it, and the site answers with
booking `PNR-4471`. A second booking for $95 is held for a person: only
80.00 is left.

```bash
openbase receipts show SESSION_ID RECEIPT_ID --out receipt.json
openbase receipts verify receipt.json --key directory.json --mandate-key ~/.openbase/mandate-key.json
# Valid receipt rcp_...
#   mandate     mdt_6f0c..., signed by key AkXI... (your key)
#   payment     120.00 USD to https://airline.example (checkout, from checkout-json), within the mandate
#   charge      payment 1 of 3, spent 120.00 of 200.00 USD after it
```

## Keys stay with the person

The private key is made and kept by the CLI (`openbase mandates keygen`,
an Ed25519 private JWK written 0600, never overwritten). The control plane
gets only:

- the public half, registered as a **mandate signer** of the project
  (`POST /v1/x/mandates/signers`); and
- signed mandates, which it verifies against a registered, unrevoked signer.

It cannot make or change a mandate: changing any field breaks the person's
signature, which the control plane checks before every charge and a verifier
checks in every receipt. Revoking a signer revokes every mandate it signed.

### Who can register a signer

Anyone with the project API key can register a signer, and an agent often
holds that key: an agent could register a key of its own and sign itself a
mandate. Where that matters, the operator sets a
[minimum hold policy](safe-actions.md) for the project and registers the
person's key with the admin key instead:

```sh
curl -X POST "$OPENBASE_URL/v1/x/admin/projects/$PROJECT/mandates/signers" \
  -H "Authorization: Bearer $OPENBASE_ADMIN_KEY" \
  -d '{"publicKey": {"kty":"OKP","crv":"Ed25519","x":"..."}, "label":"Ana"}'
```

In a project with a minimum hold policy (the project's own, or the server's),
only mandates signed by a signer the operator registered this way approve
payments; mandates of signers registered with the project API key leave
payments held for a person. The signer list shows `byOperator: true`
for the operator's.

## What a mandate bounds

A mandate file is `{"mandate": {...}, "signature": {...}}`, signed like a
receipt (JCS, RFC 8785, Ed25519, context `openbase-mandate-v0\n`):

| Field | Meaning |
|---|---|
| `version` | `openbase.mandate/v0` |
| `id` | `mdt_` and 32 lowercase hex digits |
| `project` | The project it is for; another project refuses it |
| `issuedAt`, `notBefore`, `notAfter` | When it was signed and when it is valid (`notBefore <= t < notAfter`, at most 366 days) |
| `user` | The person's public key (Ed25519 JWK); the signature's `keyid` is its thumbprint |
| `scope.origins` | 1 to 32 origins: `https://host[:port]`, or `https://*.host` for its subdomains (never the host itself, never over a public suffix such as `*.co.uk`). Matched exactly after canonicalisation: `https://airline.example.evil.test` and `https://airline-example.test` are not `https://airline.example`, and scheme and port must match |
| `scope.actions` | Which kinds of payment: `checkout`, `payment_api`, `x402` |
| `scope.currency` | One currency: an ISO 4217 code mandates know (USD, EUR, JPY, KWD, ...) or USDC or EURC (6 decimals). A payment in another currency is never converted: it is held |
| `scope.maxAmount` | The most it pays in total, canonical decimal in the currency's minor units (`200.00`, `5000` for JPY, `0.050000` for USDC) |
| `scope.perTransaction` | The most one payment may be, at most `maxAmount` |
| `scope.maxCount` | The most payments, 1 to 10000 |
| `description` | Free text for the person, optional |

## Where amounts come from

Only structured data in the held request itself, never text on the page, so
a page cannot talk a mandate into a payment:

| Kind | Source | What is read |
|---|---|---|
| `payment_api` | `stripe` | `POST api.stripe.com/v1/payment_intents` or `/v1/charges`, form-encoded: one `amount` (minor units, as Stripe defines it) and one `currency` |
| `payment_api` | `paypal` | `POST api-m.paypal.com/v2/checkout/orders` (and the sandbox): exactly one `purchase_units[].amount` (`value`, `currency_code`) |
| `checkout` | `schema.org` | A JSON body's schema.org `Order` (`totalPaymentDue`) or `Offer` (`price`, `priceCurrency`) |
| `checkout` | `payment-request` | A Payment Request-style `total.amount.{value, currency}` |
| `checkout` | `checkout-json` | An object with `currency` (or `currencyCode`, `currency_code`) and `total`, `amount`, `totalAmount`, `grandTotal` (or their snake_case forms) |
| `x402` | `x402` | An HTTP 402 response's x402 payment requirements (below) |

JSON amounts are major units (`"42.50"`, `42.5`). Any other form post, a
query string or the page's text is never read. When the request looks like a payment
but the amount is ambiguous (two different totals, no currency, an unknown
currency, more decimals than the currency has, zero or negative, a body over
256 KiB or nested past 32 levels), no amount is read, the record carries the
warning *looks like a payment, but its amount and currency could not be read
unambiguously from structured data*, and the request waits for a person.

A held record with an amount carries it as `transaction`
(`{kind, source, origin, amount, currency}`, plus `x402` for an x402
payment), its summary says "It pays 42.50 USD (checkout-json).", and it is part
of the shown digest a person's approval names.

## Approval

When the agent reports a newly held request with a transaction, the control
plane tries the session's mandates in the order the session names them
(`browserSettings.safeActions.mandates`, up to 10, each checked when the session
is created: it must be the project's, unrevoked and not ended). A mandate
approves when, at that moment:

1. its file still verifies, names this project, and is signed by its
   registered, unrevoked signer;
2. the time is in its window, the kind is in its actions, the request's origin
   is in its origins, the currency is its currency and the amount is at most
   `perTransaction`; and
3. one conditional database update charges it: not revoked, same currency, in
   the window, `spent + amount <= maxAmount` and `uses < maxCount`, the
   stored action still pending, and one charge row per session and action. Concurrent approvals of different
   payments cannot overspend, and a replayed report or a second replica cannot
   charge the same action twice.

Then the approval is recorded for the receipt (decided by `mandate:<id>`) and
sent to the agent. If the agent refuses it (a person decided first, the action
is gone), the charge is refunded. If the decision's fate is unknown (the agent
did not answer), the charge stays, since the payment may have been made: a
mandate can under-spend, never over-spend.

If the control plane stops between the charge and the decision, the hold stays
on the agent until a person decides or it times out. When the agent then
reports that it ended the action without sending it (rejected, timed out, or
its page gone), the charge is refunded. The charge is made only while the
stored action is pending, under the same lock as that report, so no charge
lands after the refund. Closing the actions of a session that ended without
such a report refunds nothing, since the payment may have been sent.

A session's receipts need a Web Bot
Auth key; without one no mandate approves anything.

A person can still reject any held payment, and the session settings cannot
make a mandate approve on timeout (`onTimeout: approve` with mandates is
refused), so nothing but a mandate or a person approves a payment.

## x402

[x402](https://x402.org) payments are HTTP 402 responses with payment
requirements. With mandates on, the agent watches the responses of requests it
let through: a 402 with a `PAYMENT-REQUIRED` header (x402 version 2) or a
version 1 JSON body, in a known asset with the `exact` scheme, is held as a
pending action of kind `x402` with the amount in the asset's currency (Base
Sepolia test USDC, and Base USDC).

An x402 payment is approved only by a mandate, and paid only by the
operator's **payer** (`OPENBASE_X402_PAYER_URL`, optional
`OPENBASE_X402_PAYER_TOKEN` sent as a bearer token): after the charge, the
control plane POSTs `{"mandateId", "x402Version", "resource", "requirement"}`
to it and expects `{"payment": "<header value>"}`. The agent then retries the
request once with the payment (`PAYMENT-SIGNATURE`, or `X-PAYMENT` for
version 1), the page gets the paid response, and the `PAYMENT-RESPONSE`
settlement goes into the receipt. A person's `approve` of an x402 action is
refused (409): a person can reject it, or let it time out, and the page gets
the 402.

OpenBase never holds a wallet. The payer is the operator's own service, which
signs payments with whatever wallet and facilitator the operator chooses. Its
tests use a local mock payer and Base Sepolia identifiers, and no real money
moves; point it at a testnet facilitator until you mean to pay.

## API

| Request | Does |
|---|---|
| `POST /v1/x/mandates/signers` `{"publicKey": JWK, "label"}` | Registers a signer (201), 409 if it is there |
| `GET /v1/x/mandates/signers` | Lists them |
| `POST /v1/x/mandates/signers/{keyId}/revoke` | Revokes one and every mandate it signed |
| `POST /v1/x/admin/projects/{id}/mandates/signers` (admin key) | Registers a signer the operator vouches for (201): under a minimum hold policy, only these signers' mandates approve payments |
| `POST /v1/x/mandates` (the signed mandate file) | Registers a mandate (201): it must verify, name this project, be signed by an active signer, not have ended, and scope no wildcard over a public suffix. 409 if it is there |
| `GET /v1/x/mandates`, `GET /v1/x/mandates/{id}` | Its bounds, `spent`, `remaining`, `uses`, `status` (`active`, `pending`, `expired`, `spent`, `revoked`) and the signed file |
| `POST /v1/x/mandates/{id}/revoke` | Revokes it at once: no later charge |

The CLI wraps them: `openbase mandates keygen | signers add|list|revoke |
create | list | show | revoke`. `create --no-register --out FILE` signs a
mandate offline for someone else to register.

## Receipts

A payment a mandate approved gets a receipt of version `openbase.receipt/v1`:
version 0's fields, plus `mandate` (the signed file), `charge` (`spentBefore`,
`spentAfter`, `use`) and `transaction` (`kind`, `source`, `merchantOrigin`,
`amount`, `currency`, `orderId` from the response's JSON or redirect, never its
text, `requestDigest`, and an x402 `settlement`). The verifier checks the
mandate's own signature and that the payment was inside it: the approval names
the mandate, the time is in its window, the origin and kind are in its scope,
the currency is its currency, the amount is at most `perTransaction`,
`spentAfter = spentBefore + amount <= maxAmount` and `use <= maxCount`. See
[receipts.md](receipts.md#mandate-receipts).

## What is formally checked

`spec/tla/MandateBudget.tla` models the budget under concurrency: three
payments, two approvers each (replayed reports, replicas, retries), a person
deciding first, decisions lost on the way, refunds. TLC checks that what a
mandate paid never exceeds its budget or count (`NoOverspend`), no payment is
above the per-payment cap, the stored spend equals the charges made, and each
action is charged at most once. `BugMandateRace.cfg` (check then charge in two
steps) fails `NoOverspend` and `BugMandateReplay.cfg` (no one-charge-per-action
key) fails `OneChargePerAction`, and `BugMandateLateCharge.cfg` (a charge that
does not check the action is still pending) fails `NoChargeAfterEnd`: a
request the agent reported it never sent keeps no charge once its refund ran.
The model catches all three.
`spec/tla/check.sh` runs them with the safe-action models.

## Limits: what mandates do not do

- Mandates are off unless a session names them, and approve only payments
  held in `hold` mode. They never pay by themselves: the page's own request
  (or, for x402, the operator's payer) makes the payment.
- They hold no card or wallet. OpenBase stores the mandate file and the
  public half of the person's key, never the private key.
- They do not refund with the merchant. A refund here gives the mandate its
  budget back for a payment that was never sent; money that left is the
  merchant's and the person's business.
- A person cannot approve an x402 payment, and the payer is only the one the
  operator configured (`OPENBASE_X402_PAYER_URL`); nothing in a page or a
  session chooses it.
- A mandate never approves a payment it cannot read: a form post, an amount in
  page text, a currency it does not name, an origin it does not list.
- The agent reads one structured amount per request. A request that charges
  more than its body says (a server that adds fees) is not caught here; the
  receipt records what the request said.
- A 402 answer to a request a person already approved is passed to the page,
  not held again.
- Up to 100 signers and 1000 mandates per project, 10 mandates per session.
