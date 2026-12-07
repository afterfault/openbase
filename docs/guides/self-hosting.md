# Run OpenBase for a team

Local mode is enough for one person on one machine. When a team, a CI
fleet or a product's agents share browsers, run one OpenBase server: saved
logins are shared through contexts, sessions keep running when a laptop
closes, and anyone with the link can watch an agent live.

## Use case

Your team's coding agents all test against a staging site behind SSO. One
person signs in once with `openbase login`; the context is saved on the
server, and every agent's session starts signed in. CI runs the same flows
against the same server, and a reviewer opens the run's recording from the
pull request.

## Pick where it runs

| Where | Use | Read |
|---|---|---|
| One machine, quickest | `openbase up` (Docker Compose underneath) | [quickstart](../quickstart.md) |
| One server you manage | the compose bundle, with your TLS proxy in front | [Docker Compose](../quickstart.md#run-with-docker-compose-directly) |
| Kubernetes | the Helm chart or the operator, optionally under gVisor | [Kubernetes](../kubernetes.md) |
| Not sure | the comparison of runtimes by use case | [choosing a runtime](../choosing-a-runtime.md) |

## Setup on one server

1. Download the compose bundle and set the public URL your team will use:

   ```sh
   curl -fsSL https://github.com/afterfault/openbase/releases/latest/download/openbase-compose.tar.gz | tar -xz
   cd openbase
   cp .env.example .env
   echo 'OPENBASE_PUBLIC_URL=https://browsers.example.com' >> .env
   docker compose up -d --wait
   ```

2. Put TLS in front of port 8080 (Caddy, nginx or your load balancer), so
   the API is `https://` and session connect URLs are `wss://`.

3. Read the admin key and create a project and key per team or app:

   ```sh
   docker compose exec openbase cat /var/lib/openbase/admin-key
   project=$(docker compose exec -T openbase openbase projects create --name web-team)
   docker compose exec -T openbase openbase keys create --project "$project" --name agents
   ```

4. Each person connects their agent to the server:

   ```sh
   export OPENBASE_URL=https://browsers.example.com OPENBASE_API_KEY=<project key>
   openbase connect claude-code            # or codex, cursor, ...
   openbase connect --check claude-code
   ```

   `openbase mcp --tunnel 3000` (or `openbase tunnel 3000`) brings a
   person's local dev server to the remote browser
   ([testing a local dev server](../mcp.md#testing-a-local-dev-server)).

5. Save a shared login once:

   ```sh
   openbase login https://staging.example.com --context staging
   ```

   Agents start signed in with `session_create` and `contextId: "staging"`.

## Benefits

- **Your data stays on your machines.** Sessions, recordings and contexts
  never go to a vendor; contexts are encrypted at rest
  ([encryption at rest](../encryption-at-rest.md)).
- **Fast and small.** From a warm pool a session is running in about 57 ms;
  a whole session uses about 225 MiB on a small page
  ([benchmarks](../benchmarks.md)).
- **Isolated.** One hardened container or Pod per session: non-root, no
  capabilities, seccomp, read-only root, resource limits
  ([architecture](../ARCHITECTURE.md#isolation-and-security-boundaries)).
- **Watchable.** Live view, recordings and [receipts](../receipts.md) for
  every run; [observability](../observability.md) for the server.
