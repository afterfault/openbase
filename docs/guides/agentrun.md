# AgentRun's `openbase` browser provider

[AgentRun](https://github.com/Parcha-ai/agentrun) gives its agents a
`browser` tool backed by a hosted browser provider (Browserbase, Kernel) or
a local Chrome. The `openbase` provider points that same tool at an OpenBase
server you run, so the browsers, and the logins in them, stay on your
machines.

> **Status:** the provider is proposed in
> [Parcha-ai/agentrun#5051](https://github.com/Parcha-ai/agentrun/pull/5051)
> and is not merged yet. Until it is, install AgentRun from that branch to
> use it. This page will follow the merged version.

## Use case

You run AgentRun's serve on your own infrastructure because the agents work
with customer data. Its `browser` tool was the one part still sending
sessions to a third-party cloud. With `openbase`, a customer portal's login
is saved as a profile on your OpenBase server and never sits at a vendor, and
long agent runs cost machine time instead of per-minute browser fees.

## Setup

1. Run OpenBase behind HTTPS. The provider only sends its key over `https:`
   and only accepts a `wss:` CDP URL on the API's own host, so the server's
   public URL must be the TLS address clients see. With the
   [compose bundle](../quickstart.md#run-with-docker-compose-directly), set
   it in `.env` before `docker compose up -d --wait`:

   ```sh
   OPENBASE_PUBLIC_URL=https://browsers.example.com
   ```

   Session `connectUrl`s then use `wss://browsers.example.com`
   ([where the connect URL must point](../quickstart.md#where-the-connect-url-must-point)).
   Put a TLS proxy (Caddy, nginx, a cloud load balancer) in front of port
   8080, or use the [Helm chart](../kubernetes.md#helm-chart) with
   `controlPlane.publicURL` and an ingress.
   [Run OpenBase for a team](self-hosting.md) has the options.

2. Create a project key for AgentRun (`openbase keys create --project ID
   --name agentrun` on the server, or the [admin API](../admin-api.md)).

3. Give AgentRun the two settings, in Settings → API Keys or in serve's
   environment:

   ```sh
   OPENBASE_API_KEY=<project key>
   OPENBASE_BASE_URL=https://browsers.example.com
   ```

4. Pick `openbase` as the browser vendor. With `auto`, AgentRun tries
   Browserbase and Kernel first, so pick it explicitly if you have keys for
   those too.

In code, the provider is a drop-in:

```ts
import { OpenBaseProvider } from "@parcha/agentrun-computer/openbase";

const browsers = new OpenBaseProvider({
  apiKey: process.env.OPENBASE_API_KEY,
  apiUrl: process.env.OPENBASE_BASE_URL,
});
```

## What maps to what

| AgentRun | OpenBase |
|---|---|
| browser session | a session (`POST /v1/sessions`), one hardened container each |
| profile | a context: cookies, storage and open tabs, saved on your server |
| `stealth` | `advancedStealth` ([stealth](../stealth.md)); OpenBase does not offer `verified` or CAPTCHA solving |
| live view | the session's live view on your server |
| usage | `startedAt`, `endedAt` and `proxyBytes` on the session record |

## Check it

AgentRun's live conformance suite runs against your server:

```sh
AGENTRUN_COMPUTER_LIVE_OPENBASE=1 COMPUTER_OPENBASE_API_KEY=... COMPUTER_OPENBASE_API_URL=https://browsers.example.com \
  pnpm --filter @parcha/agentrun-computer run conformance --provider openbase --kind browser
```

## Benefits

- The same `browser` tool and the same guarantees AgentRun gives for hosted
  browsers, because the provider runs through the Browserbase code path.
- Sessions, profiles and recordings on your own machines.
- No metering: the descriptor says `metered: false`.
