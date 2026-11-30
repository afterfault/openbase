# Web Bot Auth: agents that say who they are

OpenBase can sign the HTTP requests a session's browser makes, so a site
can check which agent sent them and decide to let it in. This follows
the IETF Web Bot Auth drafts: HTTP Message Signatures (RFC 9421), a
`Signature-Agent` header, and a key directory that verifiers fetch. Cloudflare
verifies these signatures for its customers today.

## Signing or stealth

Sites block automated traffic because they cannot tell a well-behaved agent
from abuse. A signed request states "this is agent X, run by operator Y", and
it can be checked with a public key, not guessed from heuristics. A site or
its CDN can then allow, rate-limit or charge that agent on purpose. OpenBase
does not solve CAPTCHAs or evade bot checks.

Signing is for sessions where the agent acts as itself: tests, evals, CI and
crawls. A personal session, where the agent acts in a person's own logged-in
browser, runs in [stealth mode](stealth.md) instead and does not sign: it
looks like that person's own browser (their locale, time zone and screen)
instead of a headless default, not like an agent. A session cannot do both;
asking for `botAuth` and `stealth: true` together is refused with `400`.

## Setup in 5 steps

1. **Create a signing key.** Only the public key is ever shown; the private key
   is sealed at rest with `OPENBASE_SECRET_KEY` and never returned.

   ```sh
   openbase botauth keys create
   ```

   The project's first key signs at once. A key created while others are
   published waits an hour before it signs, like a rotation (below), unless
   you pass `--activate-after`.

2. **Choose the Signature-Agent URL and scope.** The URL is where verifiers
   fetch your key directory. It must be an `https` URL on a domain you control.
   An origin alone means the well-known path. The scope lists the hosts to sign
   requests to. `*.example.com` covers every subdomain of `example.com`, but a
   wildcard over a public suffix (`*.com`, `*.github.io`, `*.co.uk`, per the
   [Public Suffix List](https://publicsuffix.org/)) is refused: use `--all` to
   sign for every host on purpose.

   ```sh
   openbase botauth settings set --agent https://bots.example.com --hosts shop.example.net,api.example.net
   # Signature-Agent: https://bots.example.com/.well-known/http-message-signatures-directory
   # Directory: https://openbase.example.com/v1/x/botauth/directories/<project>
   ```

3. **Host the directory at that URL** ([below](#host-the-directory)).

4. **Register the directory** with the sites or CDNs that verify. For
   Cloudflare, see [below](#register-with-cloudflare).

5. **Sign a session's requests.**

   ```json
   { "browserSettings": { "botAuth": { "enabled": true } } }
   ```

   Or use `openbase term --bot-auth`. A session can override the project's
   defaults: `keyId` pins a key, `signatureAgent` (another path on the same
   host as the project's, since the directory is signed for that host),
   `format` (`cloudflare`, the default, or `ietf`), and `scope` (a list of
   hosts, or `"all"`). A session that cannot sign is refused with `400` rather
   than started unsigned: no bot auth settings (so no directory for verifiers),
   no active key, a `signatureAgent` on another host, an empty scope, or an
   unknown `keyId`.

## What a signed request carries

Each in-scope `https` request gets three headers, with a fresh 64-byte nonce
and a 60-second lifetime. Plain `http` is never signed: the signature covers
the authority but not the scheme, so one sent in the clear could be copied
and reused over `https` until it expires.

```http
Signature-Agent: "https://bots.example.com/.well-known/http-message-signatures-directory"
Signature-Input: sig1=("@authority" "signature-agent");created=1795696955;keyid="DD553sLn…";alg="ed25519";expires=1795697015;nonce="jHHj…";tag="web-bot-auth"
Signature: sig1=:…:
```

`keyid` is the key's JWK thumbprint (RFC 7638). In the `ietf` format,
`Signature-Agent` is a dictionary (`sig1="https://…"`) and is covered as
`"signature-agent";key="sig1"`. All other headers, cookies included, reach the
site unchanged. A request with a header value CDP cannot pass back byte for
byte (empty, or not printable ASCII, such as a Latin-1 `0xE9` a page set) goes
unsigned instead, so signing never rewrites it.

Signing happens inside the session's sandbox, where Chromium's requests are
paused through the CDP Fetch domain. That is the same interception point the
navigation policy, resource maps and [safe-action holds](safe-actions.md)
use, and it runs after them: a request the policy refuses is never signed,
and a held request is signed only when it is approved, as it leaves, so its
signature is fresh however long it waited. Requests to hosts outside the scope are
not paused at all. Signed headers never follow a redirect: each hop is signed
only if its own host is in scope, and for its own authority.

## Keys: rotate and revoke

```sh
openbase botauth keys list
openbase botauth keys rotate            # new key published now, signs in 1 h; old one stays 24 h more
openbase botauth keys rotate --activate-after 0s --overlap 1h
openbase botauth keys revoke KEY_ID
```

- **Rotate.** Rotation publishes the new key at once. By default it starts
  signing an hour later, the directory's cache lifetime, so verifiers holding a
  cached directory have the new key before they see it. The old key stays
  published through the overlap (24 h by default, 90 days at most), so
  signatures made just before the switch still verify.
- **Revoke.** Revocation removes the key from the directory immediately.
  Running sessions stop signing with it within 15 s: they refresh their key
  every 10 s, and a key the control plane has not confirmed in the last 15 s
  does not sign, even if the control plane cannot be reached. They switch to
  another active key, or stop signing if none is left; pages keep loading
  either way. Verifiers holding a cached directory may accept its signatures
  until their copy expires, up to an hour.
- **Limits.** A project publishes at most 10 keys. A session that pins a
  revoked or retired key stops signing.

API: `GET|POST /v1/x/botauth/keys`, `POST /v1/x/botauth/keys/rotate`,
`POST /v1/x/botauth/keys/{id}/revoke`, `GET|PUT|DELETE /v1/x/botauth/settings`.

## Host the directory

The directory is the JSON Web Key Set verifiers fetch from the Signature-Agent
URL, served as `application/http-message-signatures-directory+json`. OpenBase
serves it, with no credentials, at:

- `GET /v1/x/botauth/directories/{projectId}`, for every project with settings;
- `GET /.well-known/http-message-signatures-directory`, for one project chosen
  by `OPENBASE_BOTAUTH_DIRECTORY_PROJECT`.

It carries `Cache-Control: public, max-age=3600` and a `Content-Digest`. Each
published key adds one signature over `"@authority";req` and
`"content-digest"`, tagged `http-message-signatures-directory` and valid for
24 h. A response is signed once and served again until a key or the
Signature-Agent changes, or for an hour at most. These signatures prove the operator holds each key. `@authority` is the
Signature-Agent's host, so **the directory must be served at that host**. Two
ways to do that:

- **Reverse proxy (most setups).** Map
  `https://bots.example.com/.well-known/http-message-signatures-directory` to
  `https://<openbase>/v1/x/botauth/directories/<projectId>`. Pass the body and
  the `Content-Type`, `Cache-Control`, `Content-Digest`, `Signature-Input` and
  `Signature` headers through unchanged, and do not recompress or reformat the
  body.
- **OpenBase on that domain.** If the public URL is `https://bots.example.com`,
  set `OPENBASE_BOTAUTH_DIRECTORY_PROJECT=<projectId>` and use the well-known
  path directly.

Check it with `curl -si https://bots.example.com/.well-known/http-message-signatures-directory`.

## Register with Cloudflare

Cloudflare's verified-bots program accepts Web Bot Auth. OpenBase does not
submit anything for you.

1. Host the directory at your Signature-Agent URL and check it is reachable
   over HTTPS.
2. In the Cloudflare dashboard (dash.cloudflare.com), open **Manage Account >
   Configurations**, then the **Bot Submission Form**.
3. Choose **Request Signature** as the verification method.
4. Enter your directory URL, fill in the bot's details, and submit.
5. Follow the review under **BotBase > Submission history**.

To test before or after approval, point a session at
`https://crawltest.com/cdn-cgi/web-bot-auth` with that host in the scope. That
Cloudflare endpoint reports whether the request's signature verified.

## How sites verify

A verifier reads `Signature-Agent` and fetches the directory, or uses one it
has registered. It picks the key named by `keyid`, rebuilds the signature base
from the request (`@authority` and `signature-agent`), and checks the Ed25519
signature. It also checks `created` and `expires` against its clock and
the `web-bot-auth` tag, and may refuse a repeated nonce. Cloudflare does this
at its edge. Others can use Cloudflare's open-source
[`web-bot-auth`](https://github.com/cloudflare/web-bot-auth) library.

OpenBase's integration test does exactly that. It captures what real
Chromium sends through OpenBase and checks it against the served directory
with that library under bun (`scripts/botauth-verify`), not OpenBase's own
code. The test covers: valid signatures in both formats; expired
signatures; a verifier clock 30 s behind (refused, accepted with 60 s of
skew); a rotated key (old signatures still verify during the overlap); a
revoked key (its signatures fail, and the session switches or stops
signing); out-of-scope hosts and redirect hops (never signed); cookies; and
CORS.

## Limits

- **Signature only.** A signature identifies the agent; it does not make a site
  allow it. Each site and CDN decides what verified agents may do.
- **HTTPS requests the browser makes.** Plain `http` is never signed.
  WebSocket handshakes are not seen by CDP Fetch and are not signed.
  `OPENBASE_BOTAUTH_INSECURE_HTTP=true` signs plain `http` to IP-literal hosts
  for test sites without TLS; never set it in production.
- **Signing costs page-load time.** On a 41-request test page, signing added
  about 44 ms at p50, about 1 ms per request. An allowlist pauses and signs
  only its hosts' requests, and every host keeps its HTTP cache. Other hosts'
  pages still loaded about 34 ms slower, because enabling CDP Fetch interception
  at all slows every request. `scope: "all"` pauses and signs every request.
  The numbers are in [benchmarks.md](benchmarks.md#web-bot-auth).
- **The private key is in the sandbox.** A signing session's agent downloads its
  current private key over the authenticated internal listener and keeps it in
  memory only, so per-request signing adds no network round trip. Code that
  escaped Chromium's sandbox and the container could read it while the session
  runs. Rotate or revoke a key you think exposed.
- **One clock.** Signatures use the sandbox's clock. Hosts should run NTP:
  verifiers allow little skew, and a 60-second signature lifetime leaves
  little room.
